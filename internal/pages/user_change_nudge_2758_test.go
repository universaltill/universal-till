package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#2758: the main till nudges linked additional tills (ScopeAdmin)
// after every committed user, PIN or role change, when the till setting
// sync.user_change_nudge is on. Observed through a real link: one fake
// additional till connected to the main till's hub. The hub coalesces
// nudges into per-peer dirty flags, so "nudged" is a yes/no per action.

const nudgeBearer = "bearer-nudge"

// nudgePeer is one additional till's link to the main till under test.
type nudgePeer struct {
	c      *websocket.Conn
	admins chan struct{} // one value per sync frame naming ScopeAdmin
}

// watch reads the link in the background (a read that times out would close
// the socket) and reports ScopeAdmin sync frames on p.admins.
func (p *nudgePeer) watch() {
	go func() {
		for {
			_, b, err := p.c.Read(context.Background())
			if err != nil {
				return
			}
			e, err := fleetlink.Decode(b)
			if err != nil || e.Type != fleetlink.TypeSync {
				continue
			}
			var sp fleetlink.SyncPayload
			_ = json.Unmarshal(e.Payload, &sp)
			for _, s := range sp.Scopes {
				if s == fleetlink.ScopeAdmin {
					select {
					case p.admins <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
}

// startMainLink gives dp a link hub and serves it with the sync API on a
// test server; extra registers more routes on the same mux.
func startMainLink(t *testing.T, dp *common.Deps, extra func(*http.ServeMux)) *httptest.Server {
	t.Helper()
	resetFleetCache()
	t.Cleanup(resetFleetCache)
	mux := http.NewServeMux()
	registerSyncAPI(mux, dp)
	adminRepo := registerSyncAdmin(mux, dp)
	if extra != nil {
		extra(mux)
	}
	cfg := fleetlink.DefaultConfig()
	cfg.PingInterval = 50 * time.Millisecond
	dp.Link = newSyncLinkHub(dp, cfg, adminRepo)
	registerSyncLink(mux, dp)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		dp.Link.Close()
		srv.Close()
	})
	return srv
}

// dialPeer enrols an additional till on the main till and connects its link.
func dialPeer(t *testing.T, dp *common.Deps, srv *httptest.Server, name, bearer string) *nudgePeer {
	t.Helper()
	if _, err := data.NewTillsRepo(dp.Db).InsertTill(context.Background(), name, hashBearer(bearer)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/sync/link",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + bearer}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	if _, err := nextLinkFrame(t, c); err != nil { // the main till's hello
		t.Fatal(err)
	}
	p := &nudgePeer{c: c, admins: make(chan struct{}, 64)}
	p.watch()
	return p
}

// attachNudgePeer gives dp a link hub and connects one additional till.
func attachNudgePeer(t *testing.T, dp *common.Deps) *nudgePeer {
	t.Helper()
	return dialPeer(t, dp, startMainLink(t, dp, nil), "Till 2", nudgeBearer)
}

// adminNudges waits up to window for a ScopeAdmin sync frame, consuming
// every one received so far.
func (p *nudgePeer) adminNudges(t *testing.T, window time.Duration) bool {
	t.Helper()
	select {
	case <-p.admins:
		for {
			select {
			case <-p.admins:
			default:
				return true
			}
		}
	case <-time.After(window):
		return false
	}
}

func (p *nudgePeer) wantNudge(t *testing.T, what string) {
	t.Helper()
	if !p.adminNudges(t, 3*time.Second) {
		t.Fatalf("%s: no ScopeAdmin nudge reached the additional till", what)
	}
}

func (p *nudgePeer) wantQuiet(t *testing.T, what string) {
	t.Helper()
	if p.adminNudges(t, 700*time.Millisecond) {
		t.Fatalf("%s: a ScopeAdmin nudge reached the additional till, want none", what)
	}
}

func setNudgeSetting(t *testing.T, dp *common.Deps, on bool) {
	t.Helper()
	v := "false"
	if on {
		v = "true"
	}
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), common.KeyUserChangeNudge, v); err != nil {
		t.Fatal(err)
	}
}

var nudgeAdmin = &auth.User{ID: "adm-1", Role: "admin"}

func newUsersNudgeEnv(t *testing.T, flagOn bool) (*http.ServeMux, *common.Deps, *nudgePeer) {
	t.Helper()
	mux, dp, _ := newUsersTestDeps(t)
	pin, err := auth.HashPIN("7391")
	if err != nil {
		t.Fatal(err)
	}
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", pin)
	insertTestUserWithPIN(t, dp.Db, "cash-1", "cash1", "Cash One", "cashier", pin)
	setNudgeSetting(t, dp, flagOn)
	return mux, dp, attachNudgePeer(t, dp)
}

func TestUserChangeNudge_UsersPage_FlagOn_EachChangeNudgesOnce(t *testing.T) {
	mux, dp, peer := newUsersNudgeEnv(t, true)
	insertTestUser(t, dp.Db, "target-1", "amir", "Amir", "admin")
	sa := &auth.User{ID: "sa-1", Role: "super_admin"}
	insertTestUser(t, dp.Db, "sa-1", "sa-1", "SA One", "super_admin")

	steps := []struct {
		what, path string
		form       url.Values
		as         *auth.User
	}{
		{"create user", "/api/users", url.Values{"username": {"newbie"}, "display_name": {"Newbie"}, "role": {"cashier"}}, nudgeAdmin},
		{"set PIN", "/api/users/cash-1/pin", url.Values{"pin": {"482915"}}, nudgeAdmin},
		{"deactivate", "/api/users/cash-1/active", url.Values{"active": {"0"}}, nudgeAdmin},
		{"reactivate", "/api/users/cash-1/active", url.Values{"active": {"1"}}, nudgeAdmin},
		{"role change", "/api/users/cash-1/role", url.Values{"role": {"manager"}}, nudgeAdmin},
		{"promote super admin", "/api/users/target-1/promote-super-admin", nil, sa},
	}
	for _, s := range steps {
		rec := postForm(mux, s.path, s.form, s.as)
		if rec.Code != http.StatusOK && rec.Code != http.StatusSeeOther {
			t.Fatalf("%s = %d: %s", s.what, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "login-error") {
			t.Fatalf("%s was refused: %s", s.what, rec.Body.String())
		}
		peer.wantNudge(t, s.what)
	}
}

func TestUserChangeNudge_UsersPage_RefusedChangeNudgesNothing(t *testing.T) {
	mux, _, peer := newUsersNudgeEnv(t, true)
	// An unknown role, a bad PIN format and an unknown user are all refused.
	postForm(mux, "/api/users", url.Values{"username": {"x"}, "display_name": {"X"}, "role": {"no_such_role"}}, nudgeAdmin)
	postForm(mux, "/api/users/cash-1/pin", url.Values{"pin": {"12"}}, nudgeAdmin)
	postForm(mux, "/api/users/ghost/role", url.Values{"role": {"manager"}}, nudgeAdmin)
	peer.wantQuiet(t, "refused changes")
}

func TestUserChangeNudge_UsersPage_FlagOff_NoNudge(t *testing.T) {
	mux, _, peer := newUsersNudgeEnv(t, false)
	for _, path := range []string{"/api/users/cash-1/pin", "/api/users/cash-1/role"} {
		form := url.Values{"pin": {"482915"}}
		if strings.HasSuffix(path, "role") {
			form = url.Values{"role": {"manager"}}
		}
		if rec := postForm(mux, path, form, nudgeAdmin); strings.Contains(rec.Body.String(), "login-error") {
			t.Fatalf("%s refused: %s", path, rec.Body.String())
		}
	}
	peer.wantQuiet(t, "flag off")
}

func TestUserChangeNudge_NilLinkDoesNotPanic(t *testing.T) {
	mux, dp, _ := newUsersTestDeps(t)
	pin, _ := auth.HashPIN("7391")
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", pin)
	insertTestUserWithPIN(t, dp.Db, "cash-1", "cash1", "Cash One", "cashier", pin)
	setNudgeSetting(t, dp, true) // flag on, no hub at all
	if rec := postForm(mux, "/api/users/cash-1/role", url.Values{"role": {"manager"}}, nudgeAdmin); rec.Code != http.StatusOK {
		t.Fatalf("role change with no link = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestUserChangeNudge_SyncUsersApply_EachOpNudges(t *testing.T) {
	mux, dp := newSyncUsersTestDeps(t)
	setNudgeSetting(t, dp, true)
	insertTestUserWithPIN(t, dp.Db, "cash-1", "cash1", "Cash One", "cashier", "hash-old")
	newHash, err := auth.HashPIN("482915")
	if err != nil {
		t.Fatal(err)
	}
	peer := attachNudgePeer(t, dp)

	ops := []syncUserApplyRequest{
		{Op: "create", Username: "newbie", DisplayName: "Newbie", Role: "cashier", ActorID: "adm-1"},
		{Op: "set_pin", UserID: "cash-1", PinHash: newHash, ActorID: "adm-1"},
		{Op: "set_active", UserID: "cash-1", Active: boolPtr(false), ActorID: "adm-1"},
		{Op: "set_role", UserID: "cash-1", Role: "manager", ActorID: "adm-1"},
	}
	for _, op := range ops {
		rec := postSyncUserApply(mux, applyBody(t, op), syncUsersBearer)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", op.Op, rec.Code, rec.Body.String())
		}
		peer.wantNudge(t, "sync apply "+op.Op)
	}
	// Refused: an invalid role writes nothing and nudges nothing.
	wantSyncUserError(t, postSyncUserApply(mux, applyBody(t, syncUserApplyRequest{Op: "set_role", UserID: "cash-1", Role: "no_such_role", ActorID: "adm-1"}), syncUsersBearer), http.StatusBadRequest, "invalid_role")
	peer.wantQuiet(t, "refused sync apply")
}

func TestUserChangeNudge_SyncUsersApply_FlagOff_NoNudge(t *testing.T) {
	mux, dp := newSyncUsersTestDeps(t)
	insertTestUserWithPIN(t, dp.Db, "cash-1", "cash1", "Cash One", "cashier", "hash-old")
	newHash, err := auth.HashPIN("482915")
	if err != nil {
		t.Fatal(err)
	}
	peer := attachNudgePeer(t, dp)
	rec := postSyncUserApply(mux, applyBody(t, syncUserApplyRequest{Op: "set_pin", UserID: "cash-1", PinHash: newHash, ActorID: "adm-1"}), syncUsersBearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("set_pin = %d: %s", rec.Code, rec.Body.String())
	}
	peer.wantQuiet(t, "flag off")
}

func TestUserChangeNudge_CloudDirectives_NudgeAfterCommitOnly(t *testing.T) {
	e := newUserDirectiveEnv(t)
	setNudgeSetting(t, e.dp, true)
	e.addUser(t, "u-admin", "boss", "admin", "1111", true)
	peer := attachNudgePeer(t, e.dp)
	ctx := t.Context()

	const id = "5b0a8c3e-3333-4333-8333-333333333333"
	sealed := e.seal(t, "5678", "dir-n1", "save_user", id)
	if _, err := e.hooks.SaveUser(ctx, cloudsync.UserDirective{DirectiveID: "dir-n1", Type: "save_user", CreatedBy: "owner-1", UserID: id, Create: true,
		Username: sp("nina"), DisplayName: sp("Nina"), Role: sp("cashier"), PINSealed: &sealed}); err != nil {
		t.Fatalf("create: %v", err)
	}
	peer.wantNudge(t, "save_user create")

	pinSealed := e.seal(t, "2468", "dir-n2", "set_user_pin", id)
	if _, err := e.hooks.SetUserPIN(ctx, setPIN(e, "dir-n2", id, pinSealed)); err != nil {
		t.Fatalf("set pin: %v", err)
	}
	peer.wantNudge(t, "set_user_pin")

	if _, err := e.hooks.DeactivateUser(ctx, cloudsync.UserDirective{DirectiveID: "dir-n3", Type: "deactivate_user", UserID: id}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	peer.wantNudge(t, "deactivate_user")

	// A replay changes nothing (already deactivated), a refusal writes
	// nothing: neither nudges.
	if _, err := e.hooks.DeactivateUser(ctx, cloudsync.UserDirective{DirectiveID: "dir-n3", Type: "deactivate_user", UserID: id}); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if _, err := e.hooks.SaveUser(ctx, cloudsync.UserDirective{DirectiveID: "dir-n4", Type: "save_user", UserID: id, Active: bp(true)}); err == nil {
		t.Fatal("reactivation without a PIN must be refused")
	}
	peer.wantQuiet(t, "replay and refused directive")
	e.assertNoPIN(t, []string{"5678", "2468", sealed, pinSealed})
}

func TestUserChangeNudge_CloudDirectives_FlagOff_NoNudge(t *testing.T) {
	e := newUserDirectiveEnv(t)
	e.addUser(t, "u-admin", "boss", "admin", "1111", true)
	e.addUser(t, "u-cash", "cashy", "cashier", "2222", true)
	peer := attachNudgePeer(t, e.dp)
	if _, err := e.hooks.DeactivateUser(t.Context(), cloudsync.UserDirective{DirectiveID: "dir-o1", Type: "deactivate_user", UserID: "u-cash"}); err != nil {
		t.Fatal(err)
	}
	peer.wantQuiet(t, "flag off")
}

func TestUserChangeNudge_OwnPINChange_Nudges(t *testing.T) {
	mux, svc, d := newAuthTestMux(t)
	setNudgeSetting(t, d, true)
	pin, _ := auth.HashPIN("7391")
	insertTestUserWithPIN(t, d.Db, "cash-1", "cash1", "Cash One", "cashier", pin)
	_ = svc
	peer := attachNudgePeer(t, d)
	rec := postForm(mux, "/api/pin/change", url.Values{"current_pin": {"7391"}, "new_pin": {"482915"}, "new_pin2": {"482915"}}, &auth.User{ID: "cash-1", Role: "cashier"})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("own PIN change = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	peer.wantNudge(t, "own PIN change")
}

func TestUserChangeNudge_RoleDirective_Nudges(t *testing.T) {
	e := newRoleDirectiveEnv(t)
	setNudgeSetting(t, e.dp, true)
	peer := attachNudgePeer(t, e.dp)
	if _, err := e.save(t, "dir-r1", roleKeyA, "Supervisor", []string{"refund"}, true); err != nil {
		t.Fatalf("save_role: %v", err)
	}
	peer.wantNudge(t, "save_role")
}

// Three tills (ut-docs#2758 acceptance 7): a PIN changed on additional till
// A is written through to the main till, which nudges additional till B; B
// pulls, signs the user out, accepts the new PIN and rejects the old one.
func TestUserChangeNudge_ThreeTills_PINChangeOnAReachesB(t *testing.T) {
	ctx := t.Context()
	main := newMigratedSyncDeps(t, "main.db")
	hashOf := func(pin string) string {
		h, err := auth.HashPIN(pin)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	insertTestUserWithPIN(t, main.Db, "adm-1", "adm1", "Admin One", "admin", hashOf("7391"))
	insertTestUserWithPIN(t, main.Db, "cash-1", "cash1", "Cash One", "cashier", hashOf("1111"))
	insertTestUserWithPIN(t, main.Db, "cash-2", "cash2", "Cash Two", "cashier", hashOf("2222"))
	setNudgeSetting(t, main, true)
	srv := startMainLink(t, main, func(m *http.ServeMux) { registerSyncUsers(m, main) })

	mkReplica := func(name, bearer string) *common.Deps {
		r := newMigratedSyncDeps(t, name+".db")
		if err := r.Settings.Set(ctx, "sync.primary_url", srv.URL); err != nil {
			t.Fatal(err)
		}
		if err := r.Settings.Set(ctx, "sync.bearer", bearer); err != nil {
			t.Fatal(err)
		}
		setNudgeSetting(t, r, true)
		return r
	}
	b := mkReplica("till-b", "bearer-b")
	a := mkReplica("till-a", "bearer-a")
	peerB := dialPeer(t, main, srv, "Till B", "bearer-b")
	if _, err := data.NewTillsRepo(main.Db).InsertTill(ctx, "Till A", hashBearer("bearer-a")); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	for _, r := range []*common.Deps{a, b} {
		syncPullTick(ctx, r, client, func(context.Context) {})
	}
	// B holds a live session of cash-1 and one of the unrelated cash-2.
	for id, tok := range map[string]string{"cash-1": "tok-b-1", "cash-2": "tok-b-2"} {
		if _, err := data.NewAuthRepo(b.Db).InsertSession(ctx, tok, id, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	peerB.wantQuiet(t, "setup") // drain anything the setup nudged

	// The admin sets cash-1's PIN on till A.
	usersMux := http.NewServeMux()
	initPagesI18n(t)
	a.AuthSvc = auth.NewService(a.Db)
	registerUsers(usersMux, a, a.AuthSvc)
	rec := postForm(usersMux, "/api/users/cash-1/pin", url.Values{"pin": {"482915"}}, nudgeAdmin)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "login-error") {
		t.Fatalf("set PIN on till A = %d: %s", rec.Code, rec.Body.String())
	}
	if !auth.VerifyPIN("482915", mainPinHash(t, main, "cash-1")) {
		t.Fatal("the main till did not receive the new PIN through write-through")
	}
	peerB.wantNudge(t, "PIN change on till A")

	syncPullTick(ctx, b, client, func(context.Context) {}) // B reacts to the nudge
	revoked := func(tok string) bool {
		var at *string
		if err := b.Db.QueryRow(`SELECT revoked_at FROM sessions WHERE token_hash = ?`, tok).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at != nil
	}
	if !revoked("tok-b-1") {
		t.Error("till B did not sign cash-1 out")
	}
	if revoked("tok-b-2") {
		t.Error("till B signed the unrelated cash-2 out")
	}
	svcB := auth.NewService(b.Db)
	if u, ok, _ := svcB.FindUserByPIN(ctx, "482915"); !ok || u.ID != "cash-1" {
		t.Errorf("till B does not accept the new PIN for cash-1 (found %v, %q)", ok, u.ID)
	}
	if u, ok, _ := svcB.FindUserByPIN(ctx, "1111"); ok {
		t.Errorf("till B still accepts the old PIN 1111 (user %q)", u.ID)
	}
}

func mainPinHash(t *testing.T, d *common.Deps, id string) string {
	t.Helper()
	var h string
	if err := d.Db.QueryRow(`SELECT pin_hash FROM users WHERE id = ?`, id).Scan(&h); err != nil {
		t.Fatal(err)
	}
	return h
}

// The per-till switch (ut-docs#2758): a cashier is refused and nothing is
// saved; a manager's save stores "true", an unchecked save stores "false",
// and each writes one audit row.
func TestUserChangeNudgeSetting_PostGateSaveAndAudit(t *testing.T) {
	mux, dp, _ := newUsersTestDeps(t)
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", "x")
	get := func() string {
		v, _, _ := data.NewSettingsRepo(dp.Db).Get(context.Background(), common.KeyUserChangeNudge)
		return v
	}
	auditRows := func() int {
		var n int
		if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'user_change_nudge_changed'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	rec := postForm(mux, "/api/settings/user-change-nudge", url.Values{"enabled": {"on"}}, &auth.User{ID: "cash-1", Role: "cashier"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", rec.Code)
	}
	if v := get(); v != "" || auditRows() != 0 {
		t.Fatalf("a refused save changed state: value %q, audit rows %d", v, auditRows())
	}

	if rec := postForm(mux, "/api/settings/user-change-nudge", url.Values{"enabled": {"on"}}, nudgeAdmin); rec.Code != http.StatusNoContent {
		t.Fatalf("admin save on = %d: %s", rec.Code, rec.Body.String())
	}
	if v := get(); v != "true" || auditRows() != 1 {
		t.Fatalf("after on: value %q (want true), audit rows %d (want 1)", v, auditRows())
	}
	if rec := postForm(mux, "/api/settings/user-change-nudge", url.Values{}, nudgeAdmin); rec.Code != http.StatusNoContent {
		t.Fatalf("admin save off = %d", rec.Code)
	}
	if v := get(); v != "false" || auditRows() != 2 {
		t.Fatalf("after off: value %q (want false), audit rows %d (want 2)", v, auditRows())
	}
}
