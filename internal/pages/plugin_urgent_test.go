package pages

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/switchgate"
)

const (
	urgentTestListing = "listing-pay"
	urgentTestPlugin  = "com.universaltill.payment-test"
)

// urgentRig is one till with payment plugin 1.13.0 installed from the
// marketplace, and a marketplace whose urgent list the test sets.
type urgentRig struct {
	t         *testing.T
	dp        *common.Deps
	mkt       *fakeMarketplace
	guest     []byte
	publisher ed25519.PrivateKey

	mu     sync.Mutex
	urgent []plugins.UrgentUpdate
	status int // answer of the urgent route; 0 = 200
}

func (r *urgentRig) publish(version string, change func(*plugins.Manifest)) {
	r.t.Helper()
	m := &plugins.Manifest{
		ID: urgentTestPlugin, Name: "Test Pay", Version: version,
		Entrypoint: "./plugin.wasm", Executable: "plugin.wasm", Runtime: "wasm",
		CanonicalType: "payment", DeviceArch: "any",
		Permissions: []string{"storage"},
		Entries:     []plugins.ManifestEntry{{Type: "payment", Key: "testpay", Label: "Test Pay"}},
	}
	if change != nil {
		change(m)
	}
	guest := r.guest
	if m.Description == "broken module" {
		guest = []byte("not a wasm module")
	}
	signPluginManifest(r.t, m, r.mkt.privateKey, map[string][]byte{"plugin.wasm": guest})
	if m.Author != "unsigned" {
		c := *m
		c.Signature, c.ContentSignature, c.PublisherSignature = "", "", ""
		raw, err := json.Marshal(c)
		if err != nil {
			r.t.Fatal(err)
		}
		m.PublisherSignature = hex.EncodeToString(ed25519.Sign(r.publisher, raw))
	}
	r.mkt.publishCustomTaxManifest(r.t, urgentTestListing, m, guest)
}

func (r *urgentRig) mark(versions ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.urgent = nil
	for _, v := range versions {
		r.urgent = append(r.urgent, plugins.UrgentUpdate{ListingID: urgentTestListing, PluginID: urgentTestPlugin, Version: v, Reason: "Prevents a double refund."})
	}
	resetUrgentFeed()
}

func resetUrgentFeed() {
	urgentFeed.mu.Lock()
	urgentFeed.list, urgentFeed.asked = nil, time.Time{}
	urgentFeed.mu.Unlock()
	urgentRetryAt.Range(func(k, _ any) bool { urgentRetryAt.Delete(k); return true })
}

func (r *urgentRig) version() string {
	r.t.Helper()
	v, _ := pluginInstalledVersion(r.t, r.dp, urgentTestPlugin)
	return v
}

func (r *urgentRig) state() *urgentPlugin {
	r.t.Helper()
	st, err := lockedUrgentState(r.t.Context(), r.dp)
	if err != nil {
		r.t.Fatal(err)
	}
	if st[urgentTestPlugin] == nil {
		return &urgentPlugin{}
	}
	return st[urgentTestPlugin]
}

func (r *urgentRig) tick() {
	r.t.Helper()
	urgentRetryAt.Delete(urgentTestPlugin)
	urgentUpdateTick(r.t.Context(), r.dp)
}

func (r *urgentRig) audits(action string) int {
	r.t.Helper()
	var n int
	if err := r.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action = ?`, urgentTestPlugin, action).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *urgentRig) wantWaiting(version, code string) {
	r.t.Helper()
	w := r.state().Waiting
	if w == nil || w.Version != version || w.Code != code {
		r.t.Fatalf("waiting = %+v, want %s because %s", w, version, code)
	}
}

func newUrgentRig(t *testing.T) *urgentRig {
	t.Helper()
	t.Setenv("UT_AUTH", "off") // the Plugins page and the rollback route need a manager
	initTestPaths(t)
	r := &urgentRig{t: t, guest: buildTaxAskGuest(t)}
	fPub, fPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r.publisher = fPriv
	prevKey := buildinfo.FirstPartyPublisherKey
	buildinfo.FirstPartyPublisherKey = hex.EncodeToString(fPub)
	idleWait, followWait, poll, healthy := urgentIdleWait, urgentFollowWait, urgentIdlePoll, urgentHealthyFn
	urgentIdleWait, urgentFollowWait, urgentIdlePoll = 50*time.Millisecond, 50*time.Millisecond, 5*time.Millisecond
	resetUrgentFeed()
	t.Cleanup(func() {
		buildinfo.FirstPartyPublisherKey = prevKey
		urgentIdleWait, urgentFollowWait, urgentIdlePoll, urgentHealthyFn = idleWait, followWait, poll, healthy
		resetUrgentFeed()
		plugins.PublishUrgentWaiting(false)
	})

	r.mkt = newFakeMarketplace(t, nil)
	inner := r.mkt.server.Config.Handler
	r.mkt.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/plugins/urgent-updates" {
			inner.ServeHTTP(w, req)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.status != 0 {
			w.WriteHeader(r.status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"updates": r.urgent}, "error": nil})
	})
	r.dp = newMigratedSyncDeps(t, "till.db")
	r.dp.Cfg.Marketplace = r.mkt.config()
	r.dp.Engine = pos.NewServiceWithResolver(pos.Config{}, nil)
	r.dp.SwitchGate = &switchgate.Gate{}
	r.publish("1.13.0", nil)
	if _, err := cloudInstallPlugin(t.Context(), r.dp, urgentTestListing); err != nil {
		t.Fatalf("install 1.13.0: %v", err)
	}
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("precondition: installed %q", v)
	}
	return r
}

// The owner's example: 1.14.0 is urgent, 1.14.1 is newer and ordinary. The
// till installs 1.14.0, the version that was marked, and tells the manager.
func TestUrgent_InstallsTheMarkedVersionNotTheNewest(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.publish("1.14.1", nil)
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("nothing is marked, but %q got installed", v)
	}
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("installed %q, want 1.14.0 (state %+v)", v, r.state().Waiting)
	}
	st := r.state()
	if st.Last == nil || st.Last.From != "1.13.0" || st.Last.To != "1.14.0" || st.Last.Reason == "" || st.Last.At.IsZero() || st.Waiting != nil || st.Switching != nil {
		t.Fatalf("state after the switch = %+v", st)
	}
	if r.audits("plugin_urgent_update_applied") != 1 {
		t.Fatal("no audit entry for the update")
	}
	if n, err := data.NewPluginOpenPaymentRepo(r.dp.Db).ActiveTenders(t.Context(), urgentTestPlugin); err != nil || n == 0 {
		t.Fatalf("the shop lost its tender: %d, %v", n, err)
	}
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed")
	} else {
		open()
	}
	body := pluginsPageBody(t, r.dp)
	if !strings.Contains(body, `data-testid="plugin-urgent-done"`) || !strings.Contains(body, "Prevents a double refund.") {
		t.Fatal("the Plugins page does not tell the manager what was installed")
	}
}

func TestUrgent_OldCloudChangesNothing(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.status = http.StatusNotFound
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q", v)
	}
	if _, ok, _ := r.dp.Settings.Get(t.Context(), urgentStateKey); ok {
		t.Fatal("a till with an old cloud wrote state")
	}
}

func TestUrgent_WaitsWhileSomethingIsOpen(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")

	record := func() plugins.InstallStatusRecord {
		rec, _, err := plugins.NewInstallStatusStore(r.dp.Db).Get(t.Context(), urgentTestListing)
		if err != nil {
			t.Fatal(err)
		}
		rec.UpdatedAt = ""
		return rec
	}
	before := record()
	leave := r.dp.SwitchGate.Enter(t.Context(), time.Second) // a changing request is running
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched during a request: %q", v)
	}
	r.wantWaiting("1.14.0", urgentWaitSale)
	if after := record(); after != before {
		t.Fatalf("waiting changed the install record from %+v to %+v", before, after)
	}
	leave()

	shiftCloseInFlight.Add(1) // tillRestartBlocker covers basket, tender, kiosk, self-order, shift
	r.tick()
	shiftCloseInFlight.Add(-1)
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched while a shift closes: %q", v)
	}

	release, ok := r.dp.Pm.Wasm.TryHoldPlugin(urgentTestPlugin) // stands for a call into the plugin
	if !ok {
		t.Fatal("hold")
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched during a call into the plugin: %q", v)
	}
	release()

	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("idle again, but %q is installed", v)
	}
}

// A payment that starts between the first look and closing the gate is seen by
// the second look: no switch, and the gate opens again.
func TestUrgent_LooksAgainAfterClosingTheGate(t *testing.T) {
	r := newUrgentRig(t)
	looks := 0
	prev := urgentBlockerFn
	urgentBlockerFn = func(context.Context, *common.Deps, string) string {
		if looks++; looks%2 == 0 {
			return urgentWaitPayment
		}
		return ""
	}
	t.Cleanup(func() { urgentBlockerFn = prev })
	if _, err := closeForUrgentSwitch(t.Context(), r.dp, urgentTestPlugin, 20*time.Millisecond); !errors.Is(err, errUrgentBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed")
	} else {
		open()
	}
}

// A payment or refund without a clear answer keeps the plugin that asked.
func TestUrgent_WaitsForAPaymentWithUnknownOutcome(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	ctx := t.Context()
	var method string
	if err := r.dp.Db.QueryRow(`SELECT id FROM payment_methods WHERE plugin_id = ?`, urgentTestPlugin).Scan(&method); err != nil {
		t.Fatal(err)
	}
	j := data.NewPaymentLegJournalRepo(r.dp.Db)
	add := func(id, state, m string) {
		t.Helper()
		if err := j.Append(ctx, data.LegEntry{RequestID: id, State: state, MethodID: m, AmountMinor: 500, Currency: "GBP"}); err != nil {
			t.Fatal(err)
		}
	}
	add("other", data.LegAsked, "cash") // another method's leg does not block
	if open, err := data.NewPluginOpenPaymentRepo(r.dp.Db).HasOpenPayment(ctx, urgentTestPlugin, time.Now()); err != nil || open {
		t.Fatalf("another method blocks: %v %v", open, err)
	}
	blocks := func(state string) {
		t.Helper()
		r.tick()
		if v := r.version(); v != "1.13.0" {
			t.Fatalf("switched with a leg in state %s", state)
		}
		r.wantWaiting("1.14.0", urgentWaitPayment)
		if !plugins.UrgentWaiting() {
			t.Fatal("the status bar stays silent although a manager must act")
		}
	}
	for i, chain := range [][]string{
		{data.LegAsked, data.LegUnknown, data.LegWarned},
		{data.LegAsked, data.LegCaptured, data.LegReversing, data.LegReverseFailed},
	} {
		id := "leg-" + string(rune('a'+i))
		for _, state := range chain {
			add(id, state, method)
			blocks(state)
		}
		add(id, data.LegResolved, method)
	}
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("all legs are closed, but %q is installed", v)
	}
	if plugins.UrgentWaiting() {
		t.Fatal("the status bar still warns after the update")
	}
}

func TestUrgent_NewPermissionWaitsForAManager(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.publish("1.15.0", func(m *plugins.Manifest) { m.Permissions = append(m.Permissions, "events:receive") })
	r.mark("1.15.0")
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q although it asks for more", v)
	}
	r.wantWaiting("1.15.0", urgentWaitPermission)
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if got := r.mkt.downloadTokenHits(); got != hits {
		t.Fatal("a refused version is downloaded again on every tick")
	}
	body := pluginsPageBody(t, r.dp)
	if !strings.Contains(body, `data-testid="plugin-urgent-waiting"`) || !strings.Contains(body, "new permission") {
		t.Fatal("the Plugins page does not say that an urgent update waits")
	}
	// A lower urgent version without the new permission still protects the
	// shop; the higher one keeps waiting.
	r.mark("1.14.0", "1.15.0")
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("installed %q, want 1.14.0", v)
	}
	r.tick()
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("installed %q, want 1.14.0", v)
	}
	r.wantWaiting("1.15.0", urgentWaitPermission)
}

func TestUrgent_WithoutOurPublisherSignatureNothingInstalls(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", func(m *plugins.Manifest) { m.Author = "unsigned" })
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q without our signature", v)
	}
	r.wantWaiting("1.14.0", urgentWaitManager)
}

func TestUrgent_BrokenModuleNeverReachesTheSwitch(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", func(m *plugins.Manifest) { m.Description = "broken module" })
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q", v)
	}
	r.wantWaiting("1.14.0", urgentWaitFailed)
	if !r.dp.Pm.Wasm.Loaded(urgentTestPlugin, "1.13.0") {
		t.Fatal("the old version is not loaded any more")
	}
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if r.mkt.downloadTokenHits() != hits {
		t.Fatal("a version that does not run is tried again")
	}
}

// The new version is in place and does not work: the old one comes back, and
// the shop can still take cards.
func TestUrgent_GoesBackWhenTheNewVersionDoesNotRun(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	switched := ""
	urgentHealthyFn = func(context.Context, *common.Deps, string, urgentSwitch) error {
		switched = r.version()
		return errors.New("does not start")
	}
	r.tick()
	if switched != "1.14.0" {
		t.Fatalf("health was checked on %q", switched)
	}
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q, want the old version back", v)
	}
	if !r.dp.Pm.Wasm.Loaded(urgentTestPlugin, "1.13.0") {
		t.Fatal("the old version is not loaded")
	}
	if n, _ := data.NewPluginOpenPaymentRepo(r.dp.Db).ActiveTenders(t.Context(), urgentTestPlugin); n == 0 {
		t.Fatal("the shop lost its tender")
	}
	if r.audits("plugin_urgent_update_undone") != 1 || r.audits("plugin_urgent_update_applied") != 0 {
		t.Fatal("audit does not tell that the update was undone")
	}
	if r.state().Switching != nil {
		t.Fatal("the switch is still marked as running")
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("tried again: %q", v)
	}
	r.wantWaiting("1.14.0", urgentWaitFailed)
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed")
	} else {
		open()
	}
}

// Power cut right after the switch: the next start checks it.
func TestUrgent_InterruptedSwitchIsSettledAtStart(t *testing.T) {
	r := newUrgentRig(t)
	sw := &urgentSwitch{From: "1.12.0", To: "1.13.0", Reason: "x", At: time.Now().UTC(), Tenders: 1}
	if err := editUrgentPlugin(t.Context(), r.dp, urgentTestPlugin, func(p *urgentPlugin) { p.Switching = sw }); err != nil {
		t.Fatal(err)
	}
	finishUrgentSwitchesAtStart(t.Context(), r.dp)
	if st := r.state(); st.Switching != nil || st.Last == nil || st.Last.To != "1.13.0" {
		t.Fatalf("state = %+v", st)
	}
	// Cut off before the files were switched: nothing to do, marker gone.
	if err := editUrgentPlugin(t.Context(), r.dp, urgentTestPlugin, func(p *urgentPlugin) {
		p.Last, p.Switching = nil, &urgentSwitch{From: "1.13.0", To: "1.14.0"}
	}); err != nil {
		t.Fatal(err)
	}
	finishUrgentSwitchesAtStart(t.Context(), r.dp)
	if st := r.state(); st.Switching != nil || st.Last != nil {
		t.Fatalf("state = %+v", st)
	}
}

// A manager's rollback wins over the same urgent version, also when it is
// marked again; a newer urgent version installs.
func TestUrgent_ManagerRollbackIsNotUndone(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("precondition: %q", v)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/"+urgentTestPlugin+"/rollback", strings.NewReader(`{"version":"1.13.0"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", urgentTestPlugin)
	w := httptest.NewRecorder()
	handleRollbackPlugin(r.dp)(w, req)
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("rollback left %q: %d %s", v, w.Code, w.Body)
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("the rollback was undone: %q", v)
	}
	r.wantWaiting("1.14.0", urgentWaitRolledBack)
	r.publish("1.14.2", nil)
	r.mark("1.14.0", "1.14.2")
	r.tick()
	if v := r.version(); v != "1.14.2" {
		t.Fatalf("installed %q, want the newer fix 1.14.2", v)
	}
}

// An additional till installs nothing by its own decision; it follows the
// main till, and switches an urgent payment fix only while idle.
func TestUrgent_AdditionalTillFollowsButOnlyWhileIdle(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	ctx := t.Context()
	if err := r.dp.Settings.Set(ctx, "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("an additional till updated itself to %q", v)
	}
	on := true
	rows := []data.PluginSyncRow{{ListingID: urgentTestListing, PluginID: urgentTestPlugin, PluginName: "Test Pay", Version: "1.14.0", Enabled: &on}}
	leave := r.dp.SwitchGate.Enter(ctx, time.Second)
	if convergePluginSet(ctx, r.dp, rows) {
		t.Fatal("converged although the switch had to wait")
	}
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched during a request: %q", v)
	}
	leave()
	convergePluginSet(ctx, r.dp, rows)
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("idle, but still %q", v)
	}
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed")
	} else {
		open()
	}
}

// What the plugin saved (an unknown refund it still has to check) is there
// after the update.
func TestUrgent_KeepsThePluginsOwnStorage(t *testing.T) {
	r := newUrgentRig(t)
	ctx := t.Context()
	const kept = `{"refund":"unknown"}`
	if _, err := r.dp.Db.ExecContext(ctx, `INSERT INTO plugin_storage (plugin_id, key, value, updated_at) VALUES (?, 'open-refund', ?, datetime('now'))`, urgentTestPlugin, []byte(kept)); err != nil {
		t.Fatal(err)
	}
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("precondition: %q", v)
	}
	var got []byte
	if err := r.dp.Db.QueryRowContext(ctx, `SELECT value FROM plugin_storage WHERE plugin_id = ? AND key = 'open-refund'`, urgentTestPlugin).Scan(&got); err != nil || string(got) != kept {
		t.Fatalf("the plugin's note is gone: %q, %v", got, err)
	}
}

func TestUrgent_EveryWaitCodeHasASentence(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("web", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{urgentWaitSale, urgentWaitNetwork, urgentWaitPayment, urgentWaitPermission, urgentWaitManager, urgentWaitTillOld, urgentWaitFailed, urgentWaitRolledBack} {
		if en[urgentWhyKeys[c]] == "" {
			t.Errorf("%s has no text", c)
		}
	}
}
