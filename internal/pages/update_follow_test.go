package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#2738: an additional (replica) till follows its main till's version
// by itself — exactly that version, never past it, never a downgrade, never
// mid-sale — instead of the nightly "latest" path main and standalone tills use.

func TestFollowDecision(t *testing.T) {
	base := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true, JitterDue: true}
	with := func(f func(*followInputs)) followInputs { in := base; f(&in); return in }
	for _, c := range []struct {
		name string
		in   followInputs
		act  bool
		why  string
	}{
		{"main till newer: follow", base, true, "follow"},
		{"v-prefixed versions compare", with(func(in *followInputs) { in.This, in.Target = "v1.3.0", "v1.4.0" }), true, "follow"},
		{"main or standalone till never follows", with(func(in *followInputs) { in.Replica = false }), false, "not_replica"},
		{"no target yet", with(func(in *followInputs) { in.Target = "" }), false, "not_release"},
		{"equal: nothing to do", with(func(in *followInputs) { in.Target = "1.3.0" }), false, "not_newer"},
		{"older main till: never a downgrade", with(func(in *followInputs) { in.Target = "1.2.9" }), false, "not_newer"},
		{"dev build never self-updates", with(func(in *followInputs) { in.This = "dev" }), false, "not_release"},
		{"a dev main till is no target", with(func(in *followInputs) { in.Target = "dev" }), false, "not_release"},
		{"the shop switched updates off", with(func(in *followInputs) { in.AutoEnabled = "false" }), false, "off"},
		{"explicit on still follows", with(func(in *followInputs) { in.AutoEnabled = "true" }), true, "follow"},
		{"update checks disabled on this install", with(func(in *followInputs) { in.ChecksOn = false }), false, "off"},
		{"cannot self-install (Windows/Android/unwritable)", with(func(in *followInputs) { in.Supported = false }), false, "unsupported"},
		{"open sale or self-order/table session", with(func(in *followInputs) { in.Busy = true }), false, "busy"},
		{"already attempted this target in this run", with(func(in *followInputs) { in.AttemptedThisRun = "1.4.0" }), false, "attempted"},
		{"attempted an older target this run: a new target is tried", with(func(in *followInputs) { in.AttemptedThisRun = "1.3.5" }), true, "follow"},
		{"failed last run: retried at the next start", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "failed:download" }), true, "follow"},
		{"interrupted last run: retried at the next start", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", followApplying }), true, "follow"},
		{"applied last run but still behind: never loops", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "" }), false, "no_effect"},
		{"applied an older target last run: the new one is tried", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.3.5", "" }), true, "follow"},
		// ADR-0114 §5 / ut-docs#2739: update.fleet_follow decides WHEN.
		{"next_idle: waits out the random jitter first", with(func(in *followInputs) { in.JitterDue = false }), false, "jitter_wait"},
		{"next_idle explicit: jitter due, follows", with(func(in *followInputs) { in.Policy = "next_idle" }), true, "follow"},
		{"next_idle explicit: jitter pending", with(func(in *followInputs) { in.Policy, in.JitterDue = "next_idle", false }), false, "jitter_wait"},
		{"unknown policy reads as next_idle (due)", with(func(in *followInputs) { in.Policy = "weekly" }), true, "follow"},
		{"unknown policy reads as next_idle (pending)", with(func(in *followInputs) { in.Policy, in.JitterDue = "weekly", false }), false, "jitter_wait"},
		{"nightly outside the slot waits", with(func(in *followInputs) { in.Policy = "nightly" }), false, "nightly_wait"},
		{"nightly in the slot follows (jitter ignored)", with(func(in *followInputs) { in.Policy, in.InNightlySlot, in.JitterDue = "nightly", true, false }), true, "follow"},
		{"nightly: the next-idle jitter does not apply", with(func(in *followInputs) { in.Policy, in.JitterDue = "nightly", false }), false, "nightly_wait"},
		{"nightly in the slot but a sale is open", with(func(in *followInputs) { in.Policy, in.InNightlySlot, in.Busy = "nightly", true, true }), false, "busy"},
		{"nightly outside the slot, a sale open: the wait comes first", with(func(in *followInputs) { in.Policy, in.Busy = "nightly", true }), false, "nightly_wait"},
		{"Update now overrides the nightly wait", with(func(in *followInputs) { in.Policy, in.Forced = "nightly", true }), true, "update_now"},
		{"Update now overrides the jitter wait", with(func(in *followInputs) { in.JitterDue, in.Forced = false, true }), true, "update_now"},
		{"Update now never overrides a sale (nightly wait)", with(func(in *followInputs) { in.Policy, in.Forced, in.Busy = "nightly", true, true }), false, "busy"},
		{"Update now never overrides a downgrade (nightly)", with(func(in *followInputs) { in.Policy, in.Forced, in.Target = "nightly", true, "1.2.0" }), false, "not_newer"},
		{"nightly: a no-effect target is still no_effect", with(func(in *followInputs) { in.Policy, in.LastAttempted, in.LastError = "nightly", "1.4.0", "" }), false, "no_effect"},
	} {
		t.Run(c.name, func(t *testing.T) {
			act, why := followDecision(c.in)
			if act != c.act || why != c.why {
				t.Fatalf("followDecision(%+v) = (%v, %q), want (%v, %q)", c.in, act, why, c.act, c.why)
			}
		})
	}
}

// The target is the live link's hello version, else the version the last
// ping answered with (a polling replica, or before the link is up).
func TestFollowTargetOf(t *testing.T) {
	for _, c := range []struct {
		name   string
		st     fleetlink.ClientStatus
		has    bool
		stored string
		want   string
	}{
		{"linked: the hello's version", fleetlink.ClientStatus{Linked: true, MainVersion: "1.5.0"}, true, "1.4.0", "1.5.0"},
		{"not linked: the pinged version", fleetlink.ClientStatus{MainVersion: "1.5.0"}, true, "1.4.0", "1.4.0"},
		{"no link client: the pinged version", fleetlink.ClientStatus{}, false, "1.4.0", "1.4.0"},
		{"linked, hello without a version: the pinged version", fleetlink.ClientStatus{Linked: true}, true, "1.4.0", "1.4.0"},
		{"nothing known", fleetlink.ClientStatus{}, false, "", ""},
	} {
		if got := followTargetOf(c.has, c.st, c.stored); got != c.want {
			t.Errorf("%s: followTargetOf = %q, want %q", c.name, got, c.want)
		}
	}
}

// reset forgets this run's attempt, as a restart does.
func (a *followAttempt) reset() { a.set("") }

// stubFollowSeams pins this build's version, Supported() and ApplyVersion,
// and clears the in-process attempt, restoring all of it afterwards.
func stubFollowSeams(t *testing.T, this string, supported bool, applyErr error) *[]string {
	t.Helper()
	origVer, origSupported, origApplyVersion, origApply := autoUpdateBuildVersion, autoUpdateSupported, autoUpdateApplyVersion, autoUpdateApply
	t.Cleanup(func() {
		autoUpdateBuildVersion, autoUpdateSupported, autoUpdateApplyVersion, autoUpdateApply = origVer, origSupported, origApplyVersion, origApply
		followRun.reset()
	})
	followRun.reset()
	pinFollowJitter(t, 0) // ADR-0114 §5's random wait is 0 s unless a test says otherwise
	var applied []string
	autoUpdateBuildVersion = func() string { return this }
	autoUpdateSupported = func() bool { return supported }
	autoUpdateApplyVersion = func(_ context.Context, v string, _ func() bool) error {
		applied = append(applied, v)
		return applyErr
	}
	autoUpdateApply = func(context.Context, func() bool) error {
		t.Fatal("a replica ran the nightly latest-release path")
		return nil
	}
	return &applied
}

func newFollowReplicaDeps(t *testing.T, mainVersion string) *common.Deps {
	t.Helper()
	dp := newAutoUpdateTestDeps(t)
	ctx := t.Context()
	_ = dp.Settings.Set(ctx, "sync.primary_url", "http://main.local:8080")
	_ = dp.Settings.Set(ctx, keyMainVersion, mainVersion)
	return dp
}

func TestFollowTick_InstallsExactlyTheMainTillsVersionOnce(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)

	autoUpdateTick(t.Context(), dp, tickNow)
	autoUpdateTick(t.Context(), dp, tickNow.Add(30*time.Second)) // a later tick in the same run

	if len(*applied) != 1 || (*applied)[0] != "1.4.0" {
		t.Fatalf("applied %v, want exactly one ApplyVersion(1.4.0)", *applied)
	}
	if got := settingOf(t, dp, keyFollowAttempted); got != "1.4.0" {
		t.Fatalf("%s = %q, want 1.4.0", keyFollowAttempted, got)
	}
	if got := settingOf(t, dp, keyFollowError); got != "" {
		t.Fatalf("%s = %q after a staged update, want empty", keyFollowError, got)
	}
}

// A replica never runs the nightly path, even with the switch explicitly on
// and inside its nightly window: it would install latest, past its main till.
func TestFollowTick_ReplicaNeverRunsTheNightlyPath(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.3.0") // same as this till: nothing to follow
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, tickHHMM)
	stubAutoUpdateSeams(t, updates.Status{Available: true, Latest: "9.9.9"}, updates.Status{Available: true, Latest: "9.9.9"}, true, nil)
	applied := stubFollowSeams(t, "1.3.0", true, nil) // autoUpdateApply fails the test if called

	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 0 {
		t.Fatalf("applied %v with the main till on the same version", *applied)
	}
}

// Main and standalone tills keep the nightly path; the follow never runs.
func TestFollowTick_NeverOnAMainTill(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	_ = dp.Settings.Set(t.Context(), keyMainVersion, "9.0.0") // stale, from an earlier life as a replica
	origApplyVersion := autoUpdateApplyVersion
	t.Cleanup(func() { autoUpdateApplyVersion = origApplyVersion; followRun.reset() })
	autoUpdateApplyVersion = func(context.Context, string, func() bool) error {
		t.Fatal("a main till followed a version")
		return nil
	}
	applyCalls := stubAutoUpdateSeams(t, updates.Status{Available: true}, updates.Status{Available: true}, true, nil)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, tickHHMM)

	autoUpdateTick(t.Context(), dp, tickNow)
	if *applyCalls != 1 {
		t.Fatalf("the main till's nightly apply ran %d times, want 1", *applyCalls)
	}
}

func TestFollowTick_WaitsForTheOpenSale(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)

	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 0 || settingOf(t, dp, keyFollowAttempted) != "" {
		t.Fatalf("followed mid-sale: applied %v, attempted %q", *applied, settingOf(t, dp, keyFollowAttempted))
	}

	dp.Engine = pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 2000}, nil) // the sale is done
	autoUpdateTick(t.Context(), dp, tickNow.Add(30*time.Second))
	if len(*applied) != 1 {
		t.Fatalf("applied %v once the sale cleared, want one attempt", *applied)
	}
}

// A failing release is attempted once per run (no download loop), recorded
// as failed:<code>, and retried at the next start or when the target moves.
func TestFollowTick_FailureRecordedAndNotRetriedUntilRestartOrNewTarget(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, errors.New("download: HTTP 503"))

	autoUpdateTick(t.Context(), dp, tickNow)
	autoUpdateTick(t.Context(), dp, tickNow.Add(30*time.Second))
	if len(*applied) != 1 {
		t.Fatalf("applied %v, want exactly one attempt in this run", *applied)
	}
	if got := settingOf(t, dp, keyFollowError); got != "failed:download" {
		t.Fatalf("%s = %q, want failed:download", keyFollowError, got)
	}

	followRun.reset() // the till restarts
	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 2 {
		t.Fatalf("applied %v, want a retry after the restart", *applied)
	}

	_ = dp.Settings.Set(t.Context(), keyMainVersion, "1.5.0") // the main till moved on
	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 3 || (*applied)[2] != "1.5.0" {
		t.Fatalf("applied %v, want the new target tried", *applied)
	}
}

func TestFollowErrorCode(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{selfupdate.ErrUnsupported, "unsupported"},
		{selfupdate.ErrApplyInProgress, "busy"},
		{fmt.Errorf("x: %w", selfupdate.ErrApplyInProgress), "busy"},
		{errors.New("releases API: HTTP 404"), "release"},
		{errors.New("download: HTTP 503"), "download"},
		{errors.New("checksum mismatch: got a want b"), "checksum"},
		// ADR-0178: the signature text contains "checksums.txt", so the
		// typed check must win over the substring match.
		{fmt.Errorf("%w: release v1.4.0 has no checksums.txt.sig", selfupdate.ErrSignature), "signature"},
		{errors.New("release v1.4.0 has no checksums.txt — refusing"), "checksum"},
		// Non-200 checksums.txt keeps today's code; a .sig outage is not a signature failure.
		{errors.New("checksum not found for v1.4.0: checksums.txt answered HTTP 404"), "checksum"},
		{fmt.Errorf("download release signature: %w", errors.New("HTTP 503")), "download"},
		{fmt.Errorf("no release archive for linux/arm64 (x): %w", selfupdate.ErrFileMissing), "no_archive"},
		{fmt.Errorf("no Windows installer in release v1.4.0 (x): %w", selfupdate.ErrFileMissing), "no_archive"},
		{errors.New("back up current binary: permission denied"), "install"},
		{&url.Error{Op: "Get", URL: "https://api.github.com/x", Err: errors.New("dial tcp: no route to host")}, "network"},
	} {
		if got := followErrorCode(c.err); got != c.want {
			t.Errorf("followErrorCode(%q) = %q, want %q", c.err, got, c.want)
		}
	}
}

// ut-docs#7793: tagging an error with its step must not change its code —
// the stored failed:<code> values stay as they were.
func TestFollowErrorCode_StepErrorsKeepCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.New("releases API: HTTP 502"), "release"},
		{&url.Error{Op: "Get", URL: "https://api.github.com/x", Err: errors.New("dial tcp: i/o timeout")}, "network"},
		{errors.New("checksum not found for v1.4.0: checksums.txt answered HTTP 404"), "checksum"},
		{fmt.Errorf("download release signature: %w", errors.New("HTTP 503")), "download"},
		{errors.New("checksum mismatch: got a want b"), "checksum"},
		{fmt.Errorf("%w: no sig", selfupdate.ErrSignature), "signature"},
		{errors.New("back up current binary: permission denied"), "install"},
	} {
		want := followErrorCode(c.err)
		if want != c.want {
			t.Fatalf("baseline followErrorCode(%q) = %q, want %q", c.err, want, c.want)
		}
		for _, step := range []selfupdate.Step{selfupdate.StepRelease, selfupdate.StepChecksums, selfupdate.StepDownload, selfupdate.StepVerify, selfupdate.StepInstall} {
			wrapped := &selfupdate.StepError{Step: step, Tries: 3, Transient: true, Err: c.err}
			if got := followErrorCode(wrapped); got != want {
				t.Errorf("followErrorCode(StepError{%s}(%q)) = %q, want %q", step, c.err, got, want)
			}
			if got := followErrorCode(fmt.Errorf("download: %w", wrapped)); got != followErrorCode(fmt.Errorf("download: %w", c.err)) {
				t.Errorf("download-prefixed StepError{%s}(%q) = %q", step, c.err, got)
			}
		}
	}
}

// The chip's two states: following (this till will install it by itself)
// and manual (it can't: Windows/Android/unwritable, switched off, or the
// attempt failed or didn't take).
func TestFollowCanInstall(t *testing.T) {
	base := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true}
	with := func(f func(*followInputs)) followInputs { in := base; f(&in); return in }
	for _, c := range []struct {
		name string
		in   followInputs
		want bool
	}{
		{"can follow", base, true},
		{"busy is still 'following' (it waits)", with(func(in *followInputs) { in.Busy = true }), true},
		{"applying now", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", followApplying }), true},
		{"unsupported install", with(func(in *followInputs) { in.Supported = false }), false},
		{"switched off", with(func(in *followInputs) { in.AutoEnabled = "false" }), false},
		{"checks disabled", with(func(in *followInputs) { in.ChecksOn = false }), false},
		{"this target failed", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "failed:checksum" }), false},
		{"this target applied without effect", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "" }), false},
		{"an older target failed: the new one can still follow", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.3.5", "failed:checksum" }), true},
	} {
		if got := followCanInstall(c.in); got != c.want {
			t.Errorf("%s: followCanInstall = %v, want %v", c.name, got, c.want)
		}
	}
}

// ut-docs#4053: Settings says "follows" only in a state where this till
// will install the main till's version by itself.
func TestFollowLine(t *testing.T) {
	base := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true}
	with := func(f func(*followInputs)) followInputs { in := base; f(&in); return in }
	for _, c := range []struct {
		name string
		in   followInputs
		want string
	}{
		{"behind, can follow", base, "follows"},
		{"busy still follows (it waits)", with(func(in *followInputs) { in.Busy = true }), "follows"},
		{"applying now", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", followApplying }), "follows"},
		{"level with the main till", with(func(in *followInputs) { in.Target = "1.3.0" }), "follows"},
		{"main version unknown", with(func(in *followInputs) { in.Target = "" }), "follows"},
		{"main till's updates off", with(func(in *followInputs) { in.AutoEnabled = "false" }), "main_off"},
		{"main off wins over checks off", with(func(in *followInputs) { in.AutoEnabled, in.ChecksOn = "false", false }), "main_off"},
		{"UT_UPDATE_CHECK off here, even when level", with(func(in *followInputs) { in.ChecksOn, in.Target = false, "1.3.0" }), "checks_off"},
		{"checks off wins over unsupported", with(func(in *followInputs) { in.ChecksOn, in.Supported = false, false }), "checks_off"},
		{"behind and can't replace itself", with(func(in *followInputs) { in.Supported = false }), "manual"},
		{"unsupported wins over a failed attempt", with(func(in *followInputs) {
			in.Supported, in.LastAttempted, in.LastError = false, "1.4.0", "failed:download"
		}), "manual"},
		{"level: Supported is never probed, so no manual line", with(func(in *followInputs) { in.Supported, in.Target = false, "1.3.0" }), "follows"},
		{"this target failed", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "failed:download" }), "failed"},
		{"this target applied without effect", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.4.0", "" }), "failed"},
		{"nightly: this target failed, retried next night", with(func(in *followInputs) {
			in.Policy, in.LastAttempted, in.LastError = followPolicyNightly, "1.4.0", "failed:download"
		}), "failed_nightly"},
		{"nightly: applied without effect stays failed", with(func(in *followInputs) {
			in.Policy, in.LastAttempted, in.LastError = followPolicyNightly, "1.4.0", ""
		}), "failed"},
		{"next_idle: failed stays failed", with(func(in *followInputs) {
			in.Policy, in.LastAttempted, in.LastError = followPolicyNextIdle, "1.4.0", "failed:download"
		}), "failed"},
		{"an older target failed: the new one follows", with(func(in *followInputs) { in.LastAttempted, in.LastError = "1.3.5", "failed:download" }), "follows"},
		{"arrived on the attempted target", with(func(in *followInputs) { in.This, in.LastAttempted, in.LastError = "1.4.0", "1.4.0", "" }), "follows"},
	} {
		if got := followLine(c.in); got != c.want {
			t.Errorf("%s: followLine = %q, want %q", c.name, got, c.want)
		}
	}
}

// GET /api/sync/ping carries the main till's version, so a replica without
// the live link still has a target.
func TestSyncPing_CarriesTheMainTillsVersion(t *testing.T) {
	f := newSyncLinkFixture(t)
	f.enrol(t, "Till 2", "bearer-t2")
	req := httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer bearer-t2")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	var out struct {
		Data struct {
			Version *string `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v", rec.Body, err)
	}
	if out.Data.Version == nil || *out.Data.Version == "" {
		t.Fatalf("ping = %s, want a version", rec.Body)
	}
}

// The replica's probe stores the pinged version per-till as sync.main_version
// — here against an older main till without the link, the polling case.
func TestReplicaProbe_StoresTheMainTillsVersion(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sync/ping", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"till_id": "t", "version": "1.4.0"}, "error": nil})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	replica := linkReplica(t, srv.URL, "till-2", fastLinkClientOptions())
	runReplica(t, replica, time.Hour, time.Hour)
	if !waitFor(t, 3*time.Second, func() bool { return settingOf(t, replica, keyMainVersion) == "1.4.0" }) {
		t.Fatalf("%s = %q, want 1.4.0 from the ping", keyMainVersion, settingOf(t, replica, keyMainVersion))
	}
}

// The restart gate handed to ApplyVersionWhenIdle reads the live basket: a
// sale opened while the release downloads holds the restart (ut-docs#2738
// review — the pre-download check alone would restart mid-sale).
func TestFollowTick_RestartGateReadsTheLiveBasket(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	var gate func() bool
	autoUpdateApplyVersion = func(_ context.Context, _ string, idle func() bool) error {
		gate = idle
		return nil
	}

	autoUpdateTick(t.Context(), dp, tickNow)
	if gate == nil {
		t.Fatal("the follow applied without a restart gate")
	}
	if !gate() {
		t.Fatal("gate says busy with an empty basket")
	}
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)
	if gate() {
		t.Fatal("gate says idle while a sale is open — the restart would destroy it")
	}
}

// ut-docs#3596: a resumed kiosk pay-at-counter order can be live with zero
// priced lines and only "add by hand" ones (ut-docs#3586) — its held_sales
// row was already claimed and deleted on resume, so it exists only in this
// basket. The restart gate must still treat it as busy, same as a
// priced-line basket, or an unattended auto-update loses the order outright.
func TestFollowTick_RestartGateReadsByHandOnlyBasketAsBusy(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	var gate func() bool
	autoUpdateApplyVersion = func(_ context.Context, _ string, idle func() bool) error {
		gate = idle
		return nil
	}

	autoUpdateTick(t.Context(), dp, tickNow)
	if gate == nil {
		t.Fatal("the follow applied without a restart gate")
	}

	dp.Engine.RestoreHeld(pos.BasketSnapshot{
		AddByHand: []pos.ByHandLine{{Name: "Latte", Qty: 2}},
		DisplayNo: "C-12",
	}, pos.HeldOrigin{ID: "hold-byhand-1", Label: "C-12 · Takeaway", CreatedAt: "2026-01-01 10:00:00"})
	if gate() {
		t.Fatal("gate says idle with a by-hand-only basket — the restart would lose the order")
	}
}

// selfupdate.Supported() probes the disk (a temp file in the exe dir and the
// cwd), and the status-bar chip polls every 5 s on every till. It must only
// run when a replica's target is actually newer (ut-docs#2738 review).
func TestFollowInputsOf_ProbesSupportedOnlyWhenBehind(t *testing.T) {
	origVer, origSupported := autoUpdateBuildVersion, autoUpdateSupported
	t.Cleanup(func() { autoUpdateBuildVersion, autoUpdateSupported = origVer, origSupported })
	probes := 0
	autoUpdateSupported = func() bool { probes++; return true }
	autoUpdateBuildVersion = func() string { return "1.4.0" }

	mainTill := newAutoUpdateTestDeps(t)
	_ = followInputsOf(t.Context(), mainTill)
	current := newFollowReplicaDeps(t, "1.4.0")
	_ = followInputsOf(t.Context(), current)
	if probes != 0 {
		t.Fatalf("Supported() probed %d times for a main till and a current replica, want 0", probes)
	}
	behind := newFollowReplicaDeps(t, "1.5.0")
	if in := followInputsOf(t.Context(), behind); !in.Supported || probes != 1 {
		t.Fatalf("behind replica: Supported=%v after %d probes, want true after 1", in.Supported, probes)
	}
}

// The waits are not an ADR-0114 §2 state: they report idle.
func TestFollowReportState_WaitsReportIdle(t *testing.T) {
	base := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true}
	for name, in := range map[string]followInputs{
		"jitter wait":  base,
		"nightly wait": func() followInputs { i := base; i.Policy = "nightly"; return i }(),
		"nightly wait, sale open": func() followInputs {
			i := base
			i.Policy, i.Busy = "nightly", true
			return i
		}(),
	} {
		if got := followReportState(in); got != "idle" {
			t.Errorf("%s: followReportState = %q, want idle", name, got)
		}
	}
}

func TestFollowPolicyOf(t *testing.T) {
	for in, want := range map[string]string{
		"": "next_idle", "next_idle": "next_idle", "nightly": "nightly", " nightly ": "nightly",
		"NIGHTLY": "next_idle", "weekly": "next_idle", "false": "next_idle",
	} {
		if got := followPolicyOf(in); got != want {
			t.Errorf("followPolicyOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// pinFollowJitter pins the next-idle random wait and forgets any armed one.
func pinFollowJitter(t *testing.T, d time.Duration) {
	t.Helper()
	orig := followJitterDelay
	followJitterDelay = func() time.Duration { return d }
	followJitterWait.reset()
	t.Cleanup(func() { followJitterDelay = orig; followJitterWait.reset() })
}

func TestFollowJitterDelay_IsWithinTwoMinutes(t *testing.T) {
	for range 500 {
		if d := followJitterDelay(); d < 0 || d > 120*time.Second {
			t.Fatalf("followJitterDelay = %v, want 0..120s", d)
		}
	}
}

// With a 0 s jitter the tick arms the wait, re-evaluates and acts in the same
// tick; with a longer one it does nothing until that time has passed.
func TestFollowTick_NextIdleJitter(t *testing.T) {
	t.Run("zero jitter acts in the same tick", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		pinFollowJitter(t, 0)
		autoUpdateTick(t.Context(), dp, tickNow)
		if len(*applied) != 1 {
			t.Fatalf("applied %v, want one attempt in the first tick", *applied)
		}
	})
	t.Run("jitter holds the install until it has passed", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		pinFollowJitter(t, 90*time.Second)
		autoUpdateTick(t.Context(), dp, tickNow)
		autoUpdateTick(t.Context(), dp, tickNow.Add(60*time.Second))
		if len(*applied) != 0 {
			t.Fatalf("applied %v inside the jitter", *applied)
		}
		// The deadline is kept, not re-drawn: a later tick does not push it out.
		pinned := followJitterDelay
		followJitterDelay = func() time.Duration { t.Error("jitter re-armed for the same target"); return pinned() }
		autoUpdateTick(t.Context(), dp, tickNow.Add(90*time.Second))
		if len(*applied) != 1 || (*applied)[0] != "1.4.0" {
			t.Fatalf("applied %v once the jitter passed, want one ApplyVersion(1.4.0)", *applied)
		}
	})
	t.Run("a new target draws a new jitter", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		pinFollowJitter(t, 90*time.Second)
		autoUpdateTick(t.Context(), dp, tickNow)
		_ = dp.Settings.Set(t.Context(), keyMainVersion, "1.5.0")
		autoUpdateTick(t.Context(), dp, tickNow.Add(100*time.Second)) // 1.4.0's wait is over, but the target moved
		if len(*applied) != 0 {
			t.Fatalf("applied %v for a target whose jitter had not started", *applied)
		}
		autoUpdateTick(t.Context(), dp, tickNow.Add(100*time.Second+90*time.Second))
		if len(*applied) != 1 || (*applied)[0] != "1.5.0" {
			t.Fatalf("applied %v, want ApplyVersion(1.5.0) after its own jitter", *applied)
		}
	})
	t.Run("Update now skips the wait", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		pinFollowJitter(t, time.Hour)
		drainFollowKick(t)
		onFleetUpdate(fleetlink.FleetPayload{Target: "1.4.0", Now: true}, "1.4.0")
		autoUpdateTick(t.Context(), dp, tickNow)
		if len(*applied) != 1 {
			t.Fatalf("applied %v, want the pressed update to run at once", *applied)
		}
	})
}

// Rendering the Settings page (followInputsOf) must not start the clock.
func TestFollowInputsOf_DoesNotArmTheJitter(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	pinFollowJitter(t, 0)
	if in := followInputsOf(t.Context(), dp); in.JitterDue {
		t.Fatal("JitterDue before any tick armed it")
	}
	if _, armed := followJitterWait.deadline("1.4.0"); armed {
		t.Fatal("followInputsOf armed the jitter")
	}
}

// nightly: only inside the main till's update.auto_time window plus THIS
// till's own offset.
func TestFollowTick_NightlyOnlyInTheSlot(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	pinFollowJitter(t, 0) // would act at once under next_idle
	ctx := t.Context()
	_ = dp.Settings.Set(ctx, keyFleetFollow, "nightly")
	_ = dp.Settings.Set(ctx, keyAutoUpdateTime, "03:00") // replicated from the main till
	orig := autoUpdateJitter
	t.Cleanup(func() { autoUpdateJitter = orig })
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return 7 * time.Minute }

	day := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		at   time.Duration
	}{
		{"mid-morning", 10 * time.Hour},
		{"03:00, before this till's 03:07 slot", 3 * time.Hour},
		{"03:37, the window has closed", 3*time.Hour + 37*time.Minute},
	} {
		autoUpdateTick(ctx, dp, day.Add(c.at))
		if len(*applied) != 0 {
			t.Fatalf("%s: applied %v outside the slot", c.name, *applied)
		}
	}
	autoUpdateTick(ctx, dp, day.Add(3*time.Hour+7*time.Minute))
	if len(*applied) != 1 || (*applied)[0] != "1.4.0" {
		t.Fatalf("applied %v in the slot, want one ApplyVersion(1.4.0)", *applied)
	}
}

func TestFollowTick_NightlyDefaultsTheTimeAndUpdateNowOverrides(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	pinFollowJitter(t, 0)
	ctx := t.Context()
	_ = dp.Settings.Set(ctx, keyFleetFollow, "nightly") // update.auto_time unset: 03:00
	orig := autoUpdateJitter
	t.Cleanup(func() { autoUpdateJitter = orig })
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return 0 }

	day := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	autoUpdateTick(ctx, dp, day.Add(14*time.Hour))
	if len(*applied) != 0 {
		t.Fatalf("applied %v at 14:00 under nightly", *applied)
	}
	drainFollowKick(t)
	onFleetUpdate(fleetlink.FleetPayload{Target: "1.4.0", Now: true}, "1.4.0")
	autoUpdateTick(ctx, dp, day.Add(14*time.Hour))
	if len(*applied) != 1 {
		t.Fatalf("applied %v, want Update now to override the nightly wait", *applied)
	}
}

func TestFollowInputsOf_ReadsThePolicy(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	if got := followInputsOf(t.Context(), dp).Policy; got != "next_idle" {
		t.Fatalf("unset policy = %q, want next_idle", got)
	}
	_ = dp.Settings.Set(t.Context(), keyFleetFollow, "nightly")
	if got := followInputsOf(t.Context(), dp).Policy; got != "nightly" {
		t.Fatalf("policy = %q, want nightly", got)
	}
	_ = dp.Settings.Set(t.Context(), keyFleetFollow, "garbage")
	if got := followInputsOf(t.Context(), dp).Policy; got != "next_idle" {
		t.Fatalf("garbage policy = %q, want next_idle", got)
	}
}

// A shift close in flight (cash count, Z-style totals) must not be cut by a
// restart: busy for the nightly main-till path, the follow and the restart gate.
func TestAutoUpdateBusy_ShiftCloseInFlight(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	if autoUpdateBusy(dp) {
		t.Fatal("busy with nothing open")
	}
	shiftCloseInFlight.Add(1)
	t.Cleanup(func() { shiftCloseInFlight.Store(0) })
	if !autoUpdateBusy(dp) {
		t.Fatal("not busy while a shift close is in flight")
	}
	if autoUpdateIdle(dp)() {
		t.Fatal("restart gate idle during a shift close")
	}
	if !followInputsOf(t.Context(), dp).Busy {
		t.Fatal("followInputsOf not busy during a shift close")
	}
	shiftCloseInFlight.Add(-1)
	if autoUpdateBusy(dp) {
		t.Fatal("still busy after the shift close finished")
	}
}

// probeReader reports the in-flight counter at the moment the handler reads
// its body, i.e. while CloseShift is running.
type probeReader struct{ seen *int32 }

func (p probeReader) Read([]byte) (int, error) {
	*p.seen = shiftCloseInFlight.Load()
	return 0, io.EOF
}

// The CloseShift handler itself holds the counter for its whole body.
func TestCloseShift_HoldsTheBusyCounter(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	var during int32 = -1
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/shifts/close", probeReader{&during}) // no shift_id: 400
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	CloseShift(dp).ServeHTTP(rec, req)
	if during != 1 {
		t.Fatalf("counter while the handler runs = %d, want 1", during)
	}
	if got := shiftCloseInFlight.Load(); got != 0 {
		t.Fatalf("counter after the handler = %d, want 0", got)
	}
}

// reset clears the armed jitter wait between tests (test-only: production
// never clears it; a new target replaces it).
func (w *followWait) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.target, w.notBefore = "", time.Time{}
}

// ADR-0178 section 7: a failed:signature target is not retried in the same
// run (the release may be mid-publish; the next run re-checks), but an
// operator's "Update now" is one more deliberate attempt.
func TestFollowSignatureFailureNotRetriedUnlessForced(t *testing.T) {
	in := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true,
		AttemptedThisRun: "1.4.0", LastAttempted: "1.4.0", LastError: "failed:signature"}
	if act, why := followDecision(in); act || why != "attempted" {
		t.Errorf("same-run retry = %v/%q, want refused/attempted", act, why)
	}
	if followCanInstall(in) {
		t.Error("a failed:signature target must read as manual, not following")
	}
	in.Forced = true
	if act, _ := followDecision(in); !act {
		t.Error("Update now must retry a failed:signature target")
	}
}

// ut-docs#6552: the window this till's nightly install starts in, shown on
// its Settings page.
func TestFollowNightlyWindow(t *testing.T) {
	for _, c := range []struct {
		hhmm     string
		offset   time.Duration
		from, to string
		ok       bool
	}{
		{"03:00", 7 * time.Minute, "03:07", "03:37", true},
		{"02:15", 7 * time.Minute, "02:22", "02:52", true},
		{"23:50", 15 * time.Minute, "00:05", "00:35", true},
		{"23:40", 0, "23:40", "00:10", true},
		{"bad", 0, "", "", false},
		{"25:99", 0, "", "", false},
	} {
		from, to, ok := followNightlyWindow(c.hhmm, c.offset)
		if from != c.from || to != c.to || ok != c.ok {
			t.Errorf("followNightlyWindow(%q, %v) = %q, %q, %v; want %q, %q, %v", c.hhmm, c.offset, from, to, ok, c.from, c.to, c.ok)
		}
	}
}

// ut-docs#6552: under nightly the once-per-slot-date guard replaces the
// once-per-run one, so a failed target is retried at the next night's slot.
func TestFollowDecision_NightlyRetriesAFailedTargetNextSlot(t *testing.T) {
	base := followInputs{Replica: true, This: "1.3.0", Target: "1.4.0", Supported: true, ChecksOn: true,
		Policy: followPolicyNightly, InNightlySlot: true, SlotDate: "2026-09-26", LastNightlySlot: "2026-09-25",
		AttemptedThisRun: "1.4.0", LastAttempted: "1.4.0", LastError: "failed:download"}
	if act, why := followDecision(base); !act || why != "follow" {
		t.Fatalf("new night, failed target: act=%v why=%q, want act, follow", act, why)
	}
	same := base
	same.LastNightlySlot, same.AttemptedThisRun = "2026-09-26", ""
	if act, why := followDecision(same); act || why != "attempted" {
		t.Fatalf("slot already spent: act=%v why=%q, want !act, attempted", act, why)
	}
	// A busy window does not spend the slot: only acting writes the date.
	busy := base
	busy.Busy = true
	if act, why := followDecision(busy); act || why != "busy" {
		t.Fatalf("busy: act=%v why=%q, want !act, busy", act, why)
	}
}

// nightlyFailingFixture: a nightly replica at 03:00 with a 7 min offset whose
// apply always fails; the stub asserts the slot date is stored before it runs.
// The returned *string is the slot date the next apply must find stored; the
// test sets it before each tick.
func nightlyFailingFixture(t *testing.T, applyErr error) (*common.Deps, *int, *string) {
	t.Helper()
	return nightlyFixtureAt(t, applyErr, "03:00", 7*time.Minute)
}

func nightlyFixtureAt(t *testing.T, applyErr error, autoTime string, offset time.Duration) (*common.Deps, *int, *string) {
	t.Helper()
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	ctx := t.Context()
	_ = dp.Settings.Set(ctx, keyFleetFollow, "nightly")
	_ = dp.Settings.Set(ctx, keyAutoUpdateTime, autoTime)
	orig := autoUpdateJitter
	t.Cleanup(func() { autoUpdateJitter = orig })
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return offset }
	n := 0
	want := ""
	autoUpdateApplyVersion = func(ctx context.Context, _ string, _ func() bool) error {
		n++
		if got := settingOf(t, dp, keyAutoUpdateLastAttempt); got == "" || (want != "" && got != want) {
			t.Errorf("%s = %q before the apply ran, want %q stored first", keyAutoUpdateLastAttempt, got, want)
		}
		return applyErr
	}
	return dp, &n, &want
}

func TestFollowTick_NightlyFailureRetriedNextNightOnly(t *testing.T) {
	dp, n, want := nightlyFailingFixture(t, errors.New("download: boom"))
	ctx := t.Context()
	night1 := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	night2 := night1.AddDate(0, 0, 1)
	*want = "2026-09-25"
	autoUpdateTick(ctx, dp, night1.Add(3*time.Hour+7*time.Minute))
	if got := settingOf(t, dp, keyAutoUpdateLastAttempt); got != "2026-09-25" {
		t.Fatalf("%s = %q, want 2026-09-25", keyAutoUpdateLastAttempt, got)
	}
	if got := settingOf(t, dp, keyFollowError); got != "failed:download" {
		t.Fatalf("%s = %q, want failed:download", keyFollowError, got)
	}
	for _, at := range []time.Duration{3*time.Hour + 7*time.Minute + 30*time.Second, 3*time.Hour + 30*time.Minute, 10 * time.Hour} {
		autoUpdateTick(ctx, dp, night1.Add(at))
	}
	if *n != 1 {
		t.Fatalf("%d applies on night 1, want exactly 1", *n)
	}
	*want = "2026-09-26"
	autoUpdateTick(ctx, dp, night2.Add(3*time.Hour+7*time.Minute))
	if *n != 2 {
		t.Fatalf("%d applies after night 2's slot opened, want 2 (retry without a restart)", *n)
	}
	if got := settingOf(t, dp, keyAutoUpdateLastAttempt); got != "2026-09-26" {
		t.Fatalf("%s = %q after night 2, want 2026-09-26", keyAutoUpdateLastAttempt, got)
	}
	autoUpdateTick(ctx, dp, night2.Add(3*time.Hour+8*time.Minute))
	autoUpdateTick(ctx, dp, night2.Add(3*time.Hour+30*time.Minute))
	if *n != 2 {
		t.Fatalf("%d applies after more ticks inside night 2, want still 2", *n)
	}
}

// A window that crosses midnight (23:50 + 7 min = 23:57 to 00:27) is one slot,
// dated by the night it opened: ticks either side of 00:00 apply once, the
// next night retries.
func TestFollowTick_NightlyWindowCrossingMidnightAppliesOnce(t *testing.T) {
	dp, n, want := nightlyFixtureAt(t, errors.New("download: boom"), "23:50", 7*time.Minute)
	ctx := t.Context()
	d := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	*want = "2026-09-25"
	autoUpdateTick(ctx, dp, d.Add(23*time.Hour+58*time.Minute))
	autoUpdateTick(ctx, dp, d.Add(24*time.Hour+10*time.Minute)) // 00:10 on D+1
	autoUpdateTick(ctx, dp, d.Add(24*time.Hour+26*time.Minute))
	if *n != 1 {
		t.Fatalf("%d applies across midnight, want exactly 1", *n)
	}
	*want = "2026-09-26"
	autoUpdateTick(ctx, dp, d.Add(24*time.Hour+23*time.Hour+58*time.Minute))
	if *n != 2 {
		t.Fatalf("%d applies after the next night opened, want 2", *n)
	}
}

func TestFollowTick_NightlyRestartInSameWindowDoesNotRetry(t *testing.T) {
	dp, n, _ := nightlyFailingFixture(t, errors.New("download: boom"))
	night := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	autoUpdateTick(t.Context(), dp, night.Add(3*time.Hour+7*time.Minute))
	followRun.reset() // the till restarted
	autoUpdateTick(t.Context(), dp, night.Add(3*time.Hour+10*time.Minute))
	if *n != 1 {
		t.Fatalf("%d applies, want 1: a restart in the same window must not retry", *n)
	}
}

func TestFollowTick_NightlyNoEffectNeverRetried(t *testing.T) {
	dp, n, _ := nightlyFailingFixture(t, nil) // staged, version never moves
	night := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	autoUpdateTick(t.Context(), dp, night.Add(3*time.Hour+7*time.Minute))
	autoUpdateTick(t.Context(), dp, night.AddDate(0, 0, 1).Add(3*time.Hour+7*time.Minute))
	if *n != 1 {
		t.Fatalf("%d applies, want 1: a no-effect target is never retried automatically", *n)
	}
}

func TestFollowTick_NightlyUpdateNowInSlotSpendsTheSlot(t *testing.T) {
	dp, n, _ := nightlyFailingFixture(t, errors.New("download: boom"))
	night := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	drainFollowKick(t)
	onFleetUpdate(fleetlink.FleetPayload{Target: "1.4.0", Now: true}, "1.4.0")
	autoUpdateTick(t.Context(), dp, night.Add(3*time.Hour+8*time.Minute))
	autoUpdateTick(t.Context(), dp, night.Add(3*time.Hour+9*time.Minute))
	if *n != 1 {
		t.Fatalf("%d applies in the slot, want 1 (the press spent it)", *n)
	}
	autoUpdateTick(t.Context(), dp, night.AddDate(0, 0, 1).Add(3*time.Hour+7*time.Minute))
	if *n != 2 {
		t.Fatalf("%d applies next night, want 2", *n)
	}
}

// A press outside the slot leaves the next slot free.
func TestFollowTick_NightlyUpdateNowOutsideSlotLeavesTheSlot(t *testing.T) {
	dp, n, _ := nightlyFailingFixture(t, errors.New("download: boom"))
	night := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	drainFollowKick(t)
	onFleetUpdate(fleetlink.FleetPayload{Target: "1.4.0", Now: true}, "1.4.0")
	// The fixture's stub wants the date set; outside the slot it is not, so
	// use a counting stub here.
	autoUpdateApplyVersion = func(context.Context, string, func() bool) error { *n++; return errors.New("download: boom") }
	autoUpdateTick(t.Context(), dp, night.Add(14*time.Hour))
	if got := settingOf(t, dp, keyAutoUpdateLastAttempt); got != "" {
		t.Fatalf("%s = %q after a press outside the slot, want unset", keyAutoUpdateLastAttempt, got)
	}
	autoUpdateTick(t.Context(), dp, night.AddDate(0, 0, 1).Add(3*time.Hour+7*time.Minute))
	if *n != 2 {
		t.Fatalf("%d applies, want 2 (the press, then the night's slot)", *n)
	}
}
