package pages

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginsettingsreport"
	"github.com/universaltill/universal-till/internal/pos"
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
	if m.Description == "missing function" {
		// (import "ut" "no_till_has_this" (func)): compiles, cannot start.
		guest = []byte("\x00asm\x01\x00\x00\x00\x01\x04\x01\x60\x00\x00\x02\x17\x01\x02ut\x10no_till_has_this\x00\x00")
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
	urgentFeed.list, urgentFeed.asked, urgentFeed.fetched = nil, time.Time{}, time.Time{}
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
	r.dp.SwitchGate = newSwitchGate()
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
	leave, _ := r.dp.SwitchGate.Enter(t.Context(), time.Second) // a changing request is running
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

// ut-docs#8952: the version compiles but needs a function this till does not
// have. It is not switched in, is not downloaded again, and the manager reads
// that the till needs an update.
func TestUrgent_MissingTillFunctionNeverReachesTheSwitch(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", func(m *plugins.Manifest) { m.Description = "missing function" })
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q, which cannot start here", v)
	}
	r.wantWaiting("1.14.0", urgentWaitTillOld)
	if !r.dp.Pm.Wasm.Loaded(urgentTestPlugin, "1.13.0") {
		t.Fatal("the old version is not loaded any more")
	}
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if r.mkt.downloadTokenHits() != hits {
		t.Fatal("downloaded again although this till cannot run it")
	}
	if body := pluginsPageBody(t, r.dp); !strings.Contains(body, "It needs a newer version of Universal Till") {
		t.Fatal("the Plugins page does not say why the update waits")
	}
}

// The same on an additional till that follows the main till.
func TestUrgent_AdditionalTillKeepsItsVersionWhenAFunctionIsMissing(t *testing.T) {
	for _, urgent := range []bool{false, true} {
		t.Run(fmt.Sprintf("urgent %v", urgent), func(t *testing.T) {
			r := newUrgentRig(t)
			r.publish("1.14.0", func(m *plugins.Manifest) { m.Description = "missing function" })
			if urgent {
				r.mark("1.14.0")
			}
			key := tillTooOldKey(urgentTestListing, "1.14.0")
			t.Cleanup(func() { tillTooOldRefusals.Delete(key) })
			rows := r.follower("1.14.0")
			convergePluginSet(t.Context(), r.dp, rows)
			if v := r.version(); v != "1.13.0" || !r.dp.Pm.Wasm.Loaded(urgentTestPlugin, "1.13.0") {
				t.Fatalf("installed %q, want 1.13.0 kept and loaded", v)
			}
			hits := r.mkt.downloadTokenHits()
			convergePluginSet(t.Context(), r.dp, rows)
			if r.mkt.downloadTokenHits() != hits {
				t.Fatal("downloaded again although this till cannot run it")
			}
		})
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
		return fmt.Errorf("%w: does not start", errUrgentBroken)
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
	leave, _ := r.dp.SwitchGate.Enter(ctx, time.Second)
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

// ---- Independent review of ADR-0287 (H1, M1, M2, M12, M14, M16, L1-L3, L5, L6) ----

// H1: same permissions, but a new hook and a second tender: a manager decides.
func TestUrgent_NewHookAndTenderWaitForAManager(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", func(m *plugins.Manifest) {
		m.Hooks = append(m.Hooks, plugins.ManifestHook{Event: "sale.completed", Action: "on_sale"})
		m.Entries = append(m.Entries, plugins.ManifestEntry{Type: "payment", Key: "testpay2", Label: "Test Pay Two"})
	})
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q, although it may do more than the installed version", v)
	}
	r.wantWaiting("1.14.0", urgentWaitPermission)
}

// M1: an additional till switches any version of an active payment plugin only
// while idle, also when the version is not on its list (switch off, stale list).
func TestUrgent_AdditionalTillWaitsForIdleForEveryPaymentVersion(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark() // nothing marked
	ctx := t.Context()
	if err := r.dp.Settings.Set(ctx, "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	on := true
	rows := []data.PluginSyncRow{{ListingID: urgentTestListing, PluginID: urgentTestPlugin, PluginName: "Test Pay", Version: "1.14.0", Enabled: &on}}
	leave, _ := r.dp.SwitchGate.Enter(ctx, time.Second)
	convergePluginSet(ctx, r.dp, rows)
	leave()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched the payment plugin to %q during a request", v)
	}
	convergePluginSet(ctx, r.dp, rows)
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("idle, but still %q", v)
	}
}

// M16: the additional till looks at idleness before it downloads anything.
func TestUrgent_AdditionalTillLooksBeforeItDownloads(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	ctx := t.Context()
	if err := r.dp.Settings.Set(ctx, "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	on := true
	rows := []data.PluginSyncRow{{ListingID: urgentTestListing, PluginID: urgentTestPlugin, PluginName: "Test Pay", Version: "1.14.0", Enabled: &on}}
	hits := r.mkt.downloadTokenHits()
	shiftCloseInFlight.Add(1)
	converged := convergePluginSet(ctx, r.dp, rows)
	shiftCloseInFlight.Add(-1)
	if converged || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("converged=%v, downloads %d -> %d: it downloaded while the till was busy", converged, hits, r.mkt.downloadTokenHits())
	}
}

// M2, R3: a switch that keeps the gate closed longer than its budget is given
// up: the old version comes back, the version is not failed for good, and the
// till leaves it to a manager ("install it when the till is quiet"). The time
// the gate was closed and the restore time are in the audit entry.
func TestUrgent_SlowSwitchIsGivenUp(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	prev := urgentSwitchBudget
	urgentSwitchBudget = time.Nanosecond
	r.tick()
	urgentSwitchBudget = prev
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("a switch over its budget was kept: %q", v)
	}
	if r.state().Failed["1.14.0"] {
		t.Fatal("a slow switch marked the version as failed for good")
	}
	var payload string
	if err := r.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE entity_id = ? AND action = 'plugin_urgent_update_undone'`, urgentTestPlugin).Scan(&payload); err != nil {
		t.Fatalf("no audit entry for the given-up switch: %v", err)
	}
	if !strings.Contains(payload, "gate_closed_ms") || !strings.Contains(payload, "restore_ms") {
		t.Fatalf("audit %s does not say how long the gate was closed and the restore took", payload)
	}
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed")
	} else {
		open()
	}
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if v := r.version(); v != "1.13.0" || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("tried again by itself after a slow switch: %q, downloads %d -> %d", v, hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// L3: only a version that does not load is given up for good; another error
// after the switch (a database read, a full disk) goes back and tries again.
func TestUrgent_OnlyALoadFailureIsFinal(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	urgentHealthyFn = func(context.Context, *common.Deps, string, urgentSwitch) error {
		return errors.New("disk I/O error")
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("kept %q after a failed check", v)
	}
	if r.state().Failed["1.14.0"] {
		t.Fatal("a disk error marked the version as failed for good")
	}
	urgentHealthyFn = urgentHealthy
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("not tried again: %q", v)
	}
}

// M12: a manager's rollback that ends while the switch waits for the gate wins.
func TestUrgent_RollbackWhileWaitingForTheGateWins(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	prev := urgentBlockerFn
	looks := 0
	urgentBlockerFn = func(ctx context.Context, d *common.Deps, id string) string {
		if looks++; looks == 2 { // inside closeForUrgentSwitch, before the gate
			if err := editUrgentPlugin(ctx, d, id, func(p *urgentPlugin) { p.Held = "1.14.0" }); err != nil {
				t.Error(err)
			}
		}
		return prev(ctx, d, id)
	}
	t.Cleanup(func() { urgentBlockerFn = prev })
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q although a manager rolled it back meanwhile", v)
	}
}

// M14: a tap payment that waits for a manager blocks the switch.
func TestUrgent_TapPaymentNeedingAManagerBlocks(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	if _, err := data.NewPaymentAttemptRepo(r.dp.Db).Begin(t.Context(), data.PaymentAttempt{
		Key: "tap-1", Provider: "stripe", AmountMinor: 500, Currency: "gbp", Deadline: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("switched to %q with a tap payment waiting for a manager", v)
	}
	r.wantWaiting("1.14.0", urgentWaitPayment)
}

// L1: a payment of the plugin's tender blocks also when the method row has no
// owner: the tender is routed through plugin_entries.
func TestUrgent_UnknownLegOnAnOwnerlessMethodRowBlocks(t *testing.T) {
	r := newUrgentRig(t)
	ctx := t.Context()
	if _, err := r.dp.Db.Exec(`UPDATE payment_methods SET plugin_id = NULL WHERE id = 'testpay'`); err != nil {
		t.Fatal(err)
	}
	j := data.NewPaymentLegJournalRepo(r.dp.Db)
	for _, s := range []string{data.LegAsked, data.LegUnknown} {
		if err := j.Append(ctx, data.LegEntry{RequestID: "leg-1", State: s, MethodID: "testpay", AmountMinor: 500, Currency: "GBP"}); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := data.NewPluginOpenPaymentRepo(r.dp.Db).HasOpenPayment(ctx, urgentTestPlugin, time.Now()); err != nil || !open {
		t.Fatalf("open = %v, %v: an unknown payment of the plugin's tender is not seen", open, err)
	}
}

// L6: money held on a card (held payments, PR 3143) is open until captured or
// released. The table does not exist on main yet: the test makes it.
func TestUrgent_HeldPaymentBlocks(t *testing.T) {
	r := newUrgentRig(t)
	ctx := t.Context()
	if _, err := r.dp.Db.Exec(`CREATE TABLE IF NOT EXISTS payment_holds (id TEXT PRIMARY KEY, method_id TEXT NOT NULL, state TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPluginOpenPaymentRepo(r.dp.Db)
	for _, c := range []struct {
		state string
		open  bool
	}{{"placing", true}, {"held", true}, {"capturing", true}, {"releasing", true}, {"unknown", true}, {"captured", false}, {"released", false}, {"gone", false}, {"declined", false}} {
		if _, err := r.dp.Db.Exec(`DELETE FROM payment_holds; INSERT INTO payment_holds (id, method_id, state) VALUES ('h1', 'testpay', ?)`, c.state); err != nil {
			t.Fatal(err)
		}
		if open, err := repo.HasOpenPayment(ctx, urgentTestPlugin, time.Now()); err != nil || open != c.open {
			t.Errorf("hold %s: open = %v (%v), want %v", c.state, open, err, c.open)
		}
	}
}

// L2: a list older than 30 minutes, or one the till could not fetch, means no
// urgent installs; nothing is kept for the life of the process.
func TestUrgent_StaleOrFailedListInstallsNothing(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	if got := refreshUrgentFeed(t.Context(), r.dp, urgentFeedEvery); len(got) != 1 {
		t.Fatalf("list = %+v", got)
	}
	r.mu.Lock()
	r.status = http.StatusInternalServerError
	r.mu.Unlock()
	urgentFeed.mu.Lock()
	urgentFeed.asked = time.Now().Add(-urgentFeedEvery - time.Minute)
	urgentFeed.mu.Unlock()
	if got := refreshUrgentFeed(t.Context(), r.dp, urgentFeedEvery); len(got) != 0 {
		t.Fatalf("a failed fetch kept the old list: %+v", got)
	}
	r.mu.Lock()
	r.status = 0
	r.mu.Unlock()
	resetUrgentFeed()
	refreshUrgentFeed(t.Context(), r.dp, urgentFeedEvery)
	urgentFeed.mu.Lock()
	urgentFeed.fetched = time.Now().Add(-31 * time.Minute)
	urgentFeed.asked = time.Now() // not due again
	urgentFeed.mu.Unlock()
	urgentRetryAt.Delete(urgentTestPlugin)
	urgentUpdateTick(t.Context(), r.dp)
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q from a list older than 30 minutes", v)
	}
}

// L5: an active payment plugin is in the plugin report even without
// settings, so admin can see that a till still runs an old version.
func TestUrgent_PaymentPluginWithoutSettingsIsReported(t *testing.T) {
	r := newUrgentRig(t)
	rep, err := pluginsettingsreport.Collect(t.Context(), r.dp.Db)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rep {
		if p.ID == urgentTestPlugin && p.Version == "1.13.0" {
			return
		}
	}
	t.Fatalf("report %+v lacks the payment plugin", rep)
}

// M2: a request that waited for the whole switch is refused with a message
// for the cashier, and is not run.
func TestUrgent_RequestRefusedWhileThePluginUpdates(t *testing.T) {
	r := newUrgentRig(t)
	g := newSwitchGate()
	g.Wait = 20 * time.Millisecond
	open, _ := g.TryClose()
	defer open()
	ran := false
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", nil)
	g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true })).ServeHTTP(rec, req)
	if ran || rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "The payment plugin is updating") {
		t.Fatalf("ran=%v code=%d body=%q", ran, rec.Code, rec.Body.String())
	}
	// The sale screen knows the refusal by this header. Its name must not
	// look like a plugin id (core-neutral guard).
	if got := rec.Header().Get("X-UT-Payment-Switch"); got != "1" {
		t.Fatalf("X-UT-Payment-Switch = %q, want 1", got)
	}
	_ = r
}

// L3, R3 without a loop: a switch given up for another reason than a load
// failure is tried again, but only urgentMaxTries times in all for one version,
// also across restarts (the count is in the saved state). Then a manager
// decides; only a load failure is final.
func TestUrgent_RepeatedGivenUpSwitchStopsAfterThreeTries(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	urgentHealthyFn = func(context.Context, *common.Deps, string, urgentSwitch) error {
		return context.DeadlineExceeded
	}
	for i := 0; i < urgentMaxTries; i++ {
		r.tick()
		finishUrgentSwitchesAtStart(t.Context(), r.dp)
	}
	if r.state().Failed["1.14.0"] {
		t.Fatal("a version that loads was failed for good")
	}
	urgentHealthyFn = urgentHealthy
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if v := r.version(); v != "1.13.0" || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("tried once more: %q, downloads %d -> %d", v, hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// ---- Round 2 of the review (R1-R7) ----

// R1: a switch is ended AT the limit, not after it finished: the gate is never
// closed much longer than the limit plus the restore.
func TestUrgent_SwitchIsEndedAtTheLimit(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	prev := urgentSwitchBudget
	urgentSwitchBudget = 300 * time.Millisecond
	t.Cleanup(func() { urgentSwitchBudget = prev })
	urgentSwitchStepFn = func(ctx context.Context) error { // a step that would take 10 s
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		return nil
	}
	t.Cleanup(func() { urgentSwitchStepFn = func(context.Context) error { return nil } })
	start := time.Now()
	r.tick()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the switch ran %s although its limit is %s", took, urgentSwitchBudget)
	}
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("kept %q after the limit", v)
	}
	var closedMS int64
	if err := r.dp.Db.QueryRow(`SELECT CAST(json_extract(data_json, '$.gate_closed_ms') AS INTEGER) FROM audit_log WHERE entity_id = ? AND action = 'plugin_urgent_update_undone'`, urgentTestPlugin).Scan(&closedMS); err != nil {
		t.Fatalf("no audit entry: %v", err)
	}
	if closedMS > 2000 {
		t.Fatalf("gate closed %d ms with a 300 ms limit", closedMS)
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// R7 (N07): the install calls the plugin data migration check.
func TestUrgent_ChangedDataMigrationsWaitForAManager(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	called := false
	urgentMigrationsCheckFn = func(string, string, *plugins.Manifest) error {
		called = true
		return &plugins.UrgentRefusal{Code: "permissions", Detail: "plugin data migrations differ"}
	}
	t.Cleanup(func() { urgentMigrationsCheckFn = plugins.UrgentMigrationsChanged })
	r.tick()
	if !called {
		t.Fatal("the migration check was not called")
	}
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("installed %q with changed data migrations", v)
	}
	r.wantWaiting("1.14.0", urgentWaitPermission)
}

// R5: a hook may not go away: a removed authorize hook would let a sale
// complete without authorisation.
func TestUrgent_RemovedHookWaitsForAManager(t *testing.T) {
	r := newUrgentRig(t)
	ctx := t.Context()
	// Installed: one hook. Urgent: none.
	r.publish("1.13.1", func(m *plugins.Manifest) {
		m.Hooks = []plugins.ManifestHook{{Event: "payment.authorize", Action: "authorize"}}
	})
	r.installByManager(ctx, "1.13.1")
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.13.1" {
		t.Fatalf("installed %q although it drops a hook", v)
	}
	r.wantWaiting("1.14.0", urgentWaitPermission)
}

func (r *urgentRig) follower(version string) []data.PluginSyncRow {
	r.t.Helper()
	if err := r.dp.Settings.Set(r.t.Context(), "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		r.t.Fatal(err)
	}
	on := true
	return []data.PluginSyncRow{{ListingID: urgentTestListing, PluginID: urgentTestPlugin, PluginName: "Test Pay", Version: version, Enabled: &on}}
}

// R7 (N17), R3: an additional till's slow switch goes back to the old version
// and then waits for a manager; it does not download again by itself.
func TestUrgent_AdditionalTillGoesBackAfterASlowSwitch(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	rows := r.follower("1.14.0")
	prev := urgentSwitchBudget
	urgentSwitchBudget = time.Nanosecond
	convergePluginSet(t.Context(), r.dp, rows)
	urgentSwitchBudget = prev
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("an additional till kept %q after a slow switch", v)
	}
	if r.audits("plugin_urgent_update_undone") == 0 {
		t.Fatal("no audit entry for the given-up switch")
	}
	hits := r.mkt.downloadTokenHits()
	if convergePluginSet(t.Context(), r.dp, rows) || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("downloaded again by itself after a slow switch (%d -> %d)", hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// R2: an additional till tries a version at most urgentMaxTries times when
// the switch fails after the gate closed, and the count is saved.
func TestUrgent_AdditionalTillStopsAfterThreeTries(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	rows := r.follower("1.14.0")
	urgentSwitchStepFn = func(context.Context) error { return errors.New("disk I/O error") }
	t.Cleanup(func() { urgentSwitchStepFn = func(context.Context) error { return nil } })
	for i := 0; i < urgentMaxTries; i++ {
		convergePluginSet(t.Context(), r.dp, rows)
	}
	urgentSwitchStepFn = func(context.Context) error { return nil }
	hits := r.mkt.downloadTokenHits()
	for i := 0; i < 5; i++ {
		convergePluginSet(t.Context(), r.dp, rows)
	}
	if v := r.version(); v != "1.13.0" || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("kept trying: %q, downloads %d -> %d", v, hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// R4: while the gate is closed the sale screen can ask whether a payment
// plugin switch runs, and gets the cashier's sentence.
func TestUrgent_SwitchStatusForTheSaleScreen(t *testing.T) {
	r := newUrgentRig(t)
	read := func() (bool, string) {
		rec := httptest.NewRecorder()
		urgentSwitchStatus(r.dp)(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-switch", nil))
		var out struct {
			Switching bool   `json:"switching"`
			Message   string `json:"message"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%d %s: %v", rec.Code, rec.Body.String(), err)
		}
		return out.Switching, out.Message
	}
	if on, msg := read(); on || msg != "" {
		t.Fatalf("open gate: %v %q", on, msg)
	}
	open, _ := r.dp.SwitchGate.TryClose()
	defer open()
	if on, msg := read(); !on || !strings.Contains(msg, "payment plugin is updating") {
		t.Fatalf("closed gate: %v %q", on, msg)
	}
}

func (r *urgentRig) installByManager(ctx context.Context, version string) {
	r.t.Helper()
	if _, err := cloudInstallPluginVersion(ctx, r.dp, urgentTestListing, version); err != nil {
		r.t.Fatalf("install %s: %v", version, err)
	}
	if v := r.version(); v != version {
		r.t.Fatalf("precondition: installed %q", v)
	}
}

// ---- Round 3 of the review ----

// T03, T05 (the reviewer's probe): the limit passes after the files are
// switched, while the new version is checked. The switch is given up, the old
// version is back and loaded, and the version is left to a manager.
func TestUrgent_SlowAfterTheFilesAreSwitched(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	prev := urgentSwitchBudget
	urgentSwitchBudget = 3 * time.Second // the install itself must fit
	t.Cleanup(func() { urgentSwitchBudget = prev })
	urgentHealthyFn = func(ctx context.Context, d *common.Deps, id string, sw urgentSwitch) error {
		<-ctx.Done() // the limit passes while the new version is checked
		return urgentHealthy(ctx, d, id, sw)
	}
	r.tick()
	if v := r.version(); v != "1.13.0" || !r.dp.Pm.Wasm.Loaded(urgentTestPlugin, "1.13.0") {
		t.Fatalf("the old version is not back and loaded: %q", v)
	}
	if r.state().Failed["1.14.0"] {
		t.Fatal("a slow check failed the version for good")
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// T12: the install calls the raw manifest comparison.
func TestUrgent_RawManifestCheckIsCalled(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	called := false
	urgentRawCheckFn = func(string, string) error {
		called = true
		return &plugins.UrgentRefusal{Code: "permissions", Detail: "changes connector"}
	}
	t.Cleanup(func() { urgentRawCheckFn = plugins.UrgentRawManifestChanged })
	r.tick()
	if !called || r.version() != "1.13.0" {
		t.Fatalf("called=%v installed=%q", called, r.version())
	}
	r.wantWaiting("1.14.0", urgentWaitPermission)
}

// T16: on the main till a failure after the gate closed counts as a try; after
// three the version is left to a manager and nothing downloads again.
func TestUrgent_MainTillFailureAfterTheGateCounts(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	urgentSwitchStepFn = func(context.Context) error { return errors.New("disk I/O error") }
	t.Cleanup(func() { urgentSwitchStepFn = func(context.Context) error { return nil } })
	for i := 0; i < urgentMaxTries; i++ {
		r.tick()
	}
	if n := r.state().Tries["1.14.0"]; n != urgentMaxTries {
		t.Fatalf("tries = %d, want %d", n, urgentMaxTries)
	}
	urgentSwitchStepFn = func(context.Context) error { return nil }
	hits := r.mkt.downloadTokenHits()
	r.tick()
	if v := r.version(); v != "1.13.0" || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("tried again: %q, downloads %d -> %d", v, hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// Round 3 item 1: a restore that hangs (the plugin lock is held elsewhere).
// After urgentStuckAfter the till writes an error, an audit row and a manager
// notice, and a refused request reads "The payment plugin update is stuck.
// Restart the till." When the switch ends, the gate opens and the sentence
// is the ordinary one again.
func TestUrgent_StuckSwitchIsReported(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	prevB, prevS := urgentSwitchBudget, urgentStuckAfter
	urgentSwitchBudget, urgentStuckAfter = 3*time.Second, 3500*time.Millisecond
	t.Cleanup(func() { urgentSwitchBudget, urgentStuckAfter = prevB, prevS })
	locked := make(chan struct{})
	urgentHealthyFn = func(ctx context.Context, d *common.Deps, id string, sw urgentSwitch) error {
		<-ctx.Done() // the new version is in; the limit passes
		d.PluginMu.Lock()
		close(locked)
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() { defer close(done); r.tick() }()
	select {
	case <-locked:
	case <-done:
		t.Skip("the limit passed before the probe point (machine too slow)")
	}
	refusal := func() string {
		g := r.dp.SwitchGate
		g.Wait = 20 * time.Millisecond
		rec := httptest.NewRecorder()
		g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request ran during the switch") })).
			ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/pos/tender", nil))
		return rec.Body.String()
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.audits("plugin_urgent_update_stuck") == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if r.audits("plugin_urgent_update_stuck") == 0 {
		t.Error("no audit row for a stuck switch")
	}
	if body := refusal(); !strings.Contains(body, "The payment plugin update is stuck. Restart the till.") {
		t.Errorf("refusal while stuck = %q", body)
	}
	if w := r.state().Waiting; w == nil || w.Code != urgentWaitStuck {
		t.Errorf("waiting = %+v, want the stuck notice", w)
	}
	rec := httptest.NewRecorder()
	urgentSwitchStatus(r.dp)(rec, httptest.NewRequest(http.MethodGet, "/api/plugin-switch", nil))
	if !strings.Contains(rec.Body.String(), "stuck") {
		t.Errorf("status while stuck = %s", rec.Body.String())
	}
	r.dp.PluginMu.Unlock()
	<-done
	if open, ok := r.dp.SwitchGate.TryClose(); !ok {
		t.Fatal("the gate stayed closed after the switch ended")
	} else {
		open()
	}
	if urgentStuck.Load() {
		t.Fatal("still marked stuck after the switch ended")
	}
}

// ---- Round 4 of the review (the reviewer's probes) ----

func stuckRig(t *testing.T) *urgentRig {
	t.Helper()
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	pb, ps := urgentSwitchBudget, urgentStuckAfter
	urgentSwitchBudget, urgentStuckAfter = 3*time.Second, 3500*time.Millisecond
	t.Cleanup(func() { urgentSwitchBudget, urgentStuckAfter = pb, ps; urgentStuck.Store(false) })
	return r
}

func waitForStuck(t *testing.T, r *urgentRig) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for r.audits("plugin_urgent_update_stuck") == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if r.audits("plugin_urgent_update_stuck") == 0 {
		t.Fatal("no stuck audit row")
	}
}

// restarted is the till after a restart: a fresh gate and lock, the flag
// cleared, the start-up step run.
func (r *urgentRig) restarted() *common.Deps {
	r.t.Helper()
	d2 := &common.Deps{} // exported fields only: a fresh lock, like a new process
	src, dst := reflect.ValueOf(r.dp).Elem(), reflect.ValueOf(d2).Elem()
	for i := 0; i < src.NumField(); i++ {
		if f := src.Type().Field(i); f.IsExported() && f.Name != "PluginMu" {
			dst.Field(i).Set(src.Field(i))
		}
	}
	d2.SwitchGate = newSwitchGate()
	urgentStuck.Store(false)
	urgentHealthyFn = urgentHealthy
	finishUrgentSwitchesAtStart(r.t.Context(), d2)
	return d2
}

// Round 4 item 1 and 3: the restore hung after the database went back. After
// a restart the earlier version runs, the stuck notice is gone at start-up,
// and the till does not try the same version again by itself.
func TestUrgent_StuckVersionIsNotRetriedAfterARestart(t *testing.T) {
	r := stuckRig(t)
	locked := make(chan struct{})
	urgentHealthyFn = func(ctx context.Context, d *common.Deps, id string, sw urgentSwitch) error {
		<-ctx.Done()
		d.PluginMu.Lock()
		close(locked)
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() { defer close(done); r.tick() }()
	select {
	case <-locked:
	case <-done:
		t.Skip("the limit passed before the probe point (machine too slow)")
	}
	waitForStuck(t, r)
	t.Cleanup(func() { r.dp.PluginMu.Unlock(); <-done })
	if n := r.state().Tries["1.14.0"]; n != 1 {
		t.Errorf("tries after the watchdog = %d, want 1", n)
	}
	d2 := r.restarted()
	if w := r.state().Waiting; w != nil && w.Code == urgentWaitStuck {
		t.Errorf("after start-up the notice still says stuck: %+v", w)
	}
	hits := r.mkt.downloadTokenHits()
	for i := 0; i < 3; i++ {
		urgentRetryAt.Delete(urgentTestPlugin)
		urgentUpdateTick(t.Context(), d2)
	}
	if v := r.version(); v != "1.13.0" || r.mkt.downloadTokenHits() != hits {
		t.Fatalf("tried again after the restart: %q, downloads %d -> %d", v, hits, r.mkt.downloadTokenHits())
	}
	r.wantWaiting("1.14.0", urgentWaitQuiet)
}

// Round 4 item 2: hung before the database went back. The restart finds the
// new version installed, checks it and keeps it when it is healthy (the
// power-cut rule); the stuck notice is gone.
func TestUrgent_RestartKeepsAHealthyNewVersion(t *testing.T) {
	r := stuckRig(t)
	in, never := make(chan struct{}), make(chan struct{})
	urgentHealthyFn = func(ctx context.Context, d *common.Deps, id string, sw urgentSwitch) error {
		close(in)
		<-never
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() { defer close(done); r.tick() }()
	select {
	case <-in:
	case <-done:
		t.Skip("the limit passed before the probe point (machine too slow)")
	}
	waitForStuck(t, r)
	t.Cleanup(func() { close(never); <-done })
	r.restarted()
	st := r.state()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("a healthy new version was not kept after the restart: %q", v)
	}
	if st.Waiting != nil && st.Waiting.Code == urgentWaitStuck {
		t.Fatalf("after the restart the notice still says stuck: %+v", st.Waiting)
	}
}

// Round 4 (the reviewer's first probe): the stuck switch ends by itself; the
// "restart the till" notice goes away with it.
func TestUrgent_StuckSwitchThatEndsTakesTheNoticeAway(t *testing.T) {
	r := stuckRig(t)
	locked := make(chan struct{})
	urgentHealthyFn = func(ctx context.Context, d *common.Deps, id string, sw urgentSwitch) error {
		<-ctx.Done()
		d.PluginMu.Lock()
		close(locked)
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() { defer close(done); r.tick() }()
	select {
	case <-locked:
	case <-done:
		t.Skip("the limit passed before the probe point (machine too slow)")
	}
	waitForStuck(t, r)
	r.dp.PluginMu.Unlock()
	<-done
	if w := r.state().Waiting; w == nil || w.Code != urgentWaitQuiet {
		t.Fatalf("after the switch ended the notice is %+v, want the quiet one", w)
	}
}

// Reviewer finding on 3166: a give-up faster than a millisecond rounds both
// times to 0, and the undone row then left them out. The undone row always
// says both times, 0 included.
func TestUrgent_UndoneAuditAlwaysCarriesTheTimes(t *testing.T) {
	r := newUrgentRig(t)
	auditUrgent(context.Background(), r.dp, "plugin_urgent_update_undone", urgentTestPlugin, urgentSwitch{From: "1.13.0", To: "1.14.0", Reason: "test"}, nil)
	var payload string
	if err := r.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE entity_id = ? AND action = 'plugin_urgent_update_undone'`, urgentTestPlugin).Scan(&payload); err != nil {
		t.Fatalf("no undone audit row: %v", err)
	}
	if !strings.Contains(payload, `"gate_closed_ms":0`) || !strings.Contains(payload, `"restore_ms":0`) {
		t.Fatalf("undone audit %s leaves out a time under a millisecond", payload)
	}
}

// Reviewer finding on the train (3173): a switch undone at start-up has no
// clock, so how long the gate was closed is not known. The row leaves the
// field out instead of saying 0; the restore time is measured and stays.
func TestUrgent_UndoneAtStartLeavesOutTheUnknownGateTime(t *testing.T) {
	r := newUrgentRig(t)
	r.publish("1.14.0", nil)
	r.mark("1.14.0")
	r.tick()
	if v := r.version(); v != "1.14.0" {
		t.Fatalf("precondition: %q", v)
	}
	// Power cut right after the switch, and the new version does not start.
	if err := editUrgentPlugin(t.Context(), r.dp, urgentTestPlugin, func(p *urgentPlugin) {
		p.Switching = &urgentSwitch{From: "1.13.0", To: "1.14.0", Reason: "x", At: time.Now().UTC(), Tenders: 1}
	}); err != nil {
		t.Fatal(err)
	}
	urgentHealthyFn = func(context.Context, *common.Deps, string, urgentSwitch) error { return errUrgentBroken }
	finishUrgentSwitchesAtStart(t.Context(), r.dp)
	if v := r.version(); v != "1.13.0" {
		t.Fatalf("not undone at start: %q", v)
	}
	var payload string
	if err := r.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE entity_id = ? AND action = 'plugin_urgent_update_undone'`, urgentTestPlugin).Scan(&payload); err != nil {
		t.Fatalf("no undone audit row: %v", err)
	}
	if strings.Contains(payload, "gate_closed_ms") || !strings.Contains(payload, "restore_ms") {
		t.Fatalf("undone audit %s: want no gate_closed_ms (unknown) and a restore_ms", payload)
	}
}
