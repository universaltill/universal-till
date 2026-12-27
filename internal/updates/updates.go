// Package updates does a best-effort background check of the GitHub Releases
// API and reports whether a newer version is available, so the till can show an
// "update available" hint in its status bar. Offline-first: every failure is
// silent, it runs on a background goroutine, and it never touches checkout.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/releasesource"
)

// buildSource is the release source stamped into this build
// (buildinfo.ReleasesBaseURL, ut-docs#4080; empty = our GitHub). Package vars
// so tests can stamp one without ldflags.
var buildSource, buildSourceErr = releasesource.Build()

// buildCheckURL is the build's own "latest release" URL, or "" when the
// stamped value is unusable (the check then runs only from the env override;
// it never falls back to our GitHub).
func buildCheckURL() string {
	if buildSourceErr != nil {
		return ""
	}
	return buildSource.LatestURL()
}

// releasesURL is what the check polls: the build's own releases URL, or an
// operator override from UT_UPDATE_RELEASES_URL (read once at start-up) — for
// an air-gapped till pointed at a local mirror of the releases API, and for
// the e2e harness's fake release server (ut-docs#3940). It only decides where
// the till LEARNS about a release and its release notes: internal/selfupdate
// downloads the update itself from the build-time buildinfo.ReleasesBaseURL,
// which this variable never changes. Also a test seam: tests point it at a
// local httptest server so no test ever talks to the real GitHub API. ""
// means there is nothing to poll.
var releasesURL = releasesURLFromEnv()

// releasesURLFromEnv reads UT_UPDATE_RELEASES_URL; anything but an absolute
// http(s) URL is ignored and the build's URL is used (Start logs that — this
// runs at package init, before logging is configured).
func releasesURLFromEnv() string {
	v := strings.TrimSpace(os.Getenv("UT_UPDATE_RELEASES_URL"))
	if v == "" {
		return buildCheckURL()
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return buildCheckURL()
	}
	return v
}

// Status is the latest known release info.
type Status struct {
	Available bool   // a newer version than this build exists
	Latest    string // e.g. "0.1.3"
	URL       string // the release page
	// NotesURL is the release's release-notes.json asset (ut-docs#3940), or
	// "" when the release has none or it is not on an allowed host
	// (notesURLAllowed).
	NotesURL string
	// HeldBack: a newer release exists but SchemaSafe refused to offer it
	// (the running build is a pre-release whose data may be newer than that
	// release; ut-docs#6958). Available is false then.
	HeldBack bool
	// NotReady: a newer release this till may install exists, but the file
	// for this till's own system is not in it yet (releases are published
	// before the Mac file is built; ut-docs#8981). Available is false then.
	NotReady bool
	// NoFile: a newer release exists, but releases never have a file for this
	// till's system (32-bit Linux on ARM, an Intel Mac). Available and
	// NotReady are false then.
	NoFile bool
}

// releaseFiles names the release files this till could install for a version,
// any one of which is enough. internal/selfupdate sets it (it knows the
// system and the kind of install, and downloads by the same names). A nil
// answer means "not known": the release is offered as before. An empty one
// means that releases never have a file for this system (Status.NoFile).
var releaseFiles func(version string) []string

// SetReleaseFiles registers the names. Called once, from a package init.
func SetReleaseFiles(fn func(version string) []string) { releaseFiles = fn }

// ReleaseFiles is what this till looks for in the release of a version.
func ReleaseFiles(version string) []string {
	if releaseFiles == nil {
		return nil
	}
	return releaseFiles(version)
}

var state atomic.Value // Status

// lastCheck is when a check last ended and whether it got an answer.
var lastCheck struct {
	sync.Mutex
	at time.Time
	ok bool
}

// LastCheck reports when the till last asked for a newer version (zero:
// never in this run) and whether it got an answer. Current() alone cannot
// tell "up to date" from "no internet" (ut-docs#8701).
func LastCheck() (at time.Time, ok bool) {
	lastCheck.Lock()
	defer lastCheck.Unlock()
	return lastCheck.at, lastCheck.ok
}

// statusHooks are called, in name order of registration, after every check
// that stored a new Status (the notification centre's update row,
// ut-docs#6387). Keyed by name so a second registration under the same name
// replaces the first (tests build several tills in one process).
var (
	hooksMu     sync.Mutex
	statusHooks []statusHook
)

type statusHook struct {
	name string
	fn   func(Status)
}

// SetStatusHook registers (or replaces) the named subscriber. fn runs on the
// checker goroutine; a panic in it is recovered so a producer can never stop
// the daily check. A nil fn removes the hook.
func SetStatusHook(name string, fn func(Status)) {
	hooksMu.Lock()
	defer hooksMu.Unlock()
	for i, h := range statusHooks {
		if h.name == name {
			if fn == nil {
				statusHooks = append(statusHooks[:i], statusHooks[i+1:]...)
			} else {
				statusHooks[i].fn = fn
			}
			return
		}
	}
	if fn != nil {
		statusHooks = append(statusHooks, statusHook{name, fn})
	}
}

func runStatusHooks(st Status) {
	hooksMu.Lock()
	hs := append([]statusHook(nil), statusHooks...)
	hooksMu.Unlock()
	for _, h := range hs {
		func() {
			defer func() { _ = recover() }()
			h.fn(st)
		}()
	}
}

// outboundClient replaces http.DefaultClient (same zero timeout, same
// default transport) so the public demo till refuses these requests
// (ADR-0113 §1.6, ut-docs#2795).
var outboundClient = netaccess.NewClient(0)

// Current returns the last checked status (zero value before the first check).
func Current() Status {
	if s, ok := state.Load().(Status); ok {
		return s
	}
	return Status{}
}

// autoUpdateStuck is published by the auto-update scheduler (internal/pages,
// ut-docs#2733): auto-update is on and an update is waiting, but this install
// can't apply it itself, so the nightly attempt is silently skipped. The
// status-bar chip reads it through httpx's autoupdatestuck template func —
// same request-free, offline-safe shape as Current().
var autoUpdateStuck atomic.Bool

// SetAutoUpdateStuck records the scheduler's latest stuck decision.
func SetAutoUpdateStuck(v bool) { autoUpdateStuck.Store(v) }

// AutoUpdateStuck reports the scheduler's latest stuck decision (false until
// its first tick).
func AutoUpdateStuck() bool { return autoUpdateStuck.Load() }

// StagedChip is what the status-bar chip says about a downloaded update
// (ut-docs#8493): the version waiting and when it installs. At is local
// "HH:MM", or "" while the update window is open (it installs as soon as no
// sale is open).
type StagedChip struct {
	Version string
	At      string
	// Tomorrow: At is on a later day than today (after a skip, or once
	// tonight's window has passed).
	Tomorrow bool
}

var stagedChip atomic.Pointer[StagedChip]

// SetStagedChip is published by the scheduler every tick; a zero Version
// clears it. Like Current(), reading it makes no request and no query.
func SetStagedChip(c StagedChip) {
	if c.Version == "" {
		stagedChip.Store(nil)
		return
	}
	stagedChip.Store(&c)
}

// CurrentStagedChip returns the chip, or the zero value when nothing is staged.
func CurrentStagedChip() StagedChip {
	if c := stagedChip.Load(); c != nil {
		return *c
	}
	return StagedChip{}
}

// CheckNow performs one synchronous check (the Settings "Check for updates"
// button) and returns the freshest status. A failed check leaves the
// previously known status in place — the caller can tell it failed by
// Latest staying empty on a first-ever check.
func CheckNow(ctx context.Context) Status {
	checkOnce(ctx)
	return Current()
}

// TryCheckNow is CheckNow that also says whether the check got an answer:
// after a failed one Current() still holds the older status (ut-docs#8493).
func TryCheckNow(ctx context.Context) (Status, bool) {
	ok := checkOnce(ctx)
	return Current(), ok
}

// Start launches the background checker: once ~30s after boot, then daily, or
// hourly while the newest release lacks this till's file (NotReady).
// Set UT_UPDATE_CHECK=0 to disable (e.g. air-gapped tills). wg is marked Done
// once the checker goroutine has fully exited (ctx cancelled) — callers use
// it to wait out shutdown instead of returning while the goroutine still runs.
func Start(ctx context.Context, wg *sync.WaitGroup) {
	if !Enabled() {
		return
	}
	if buildSourceErr != nil {
		logging.L().Errorf("updates: %v; update check runs only from UT_UPDATE_RELEASES_URL", buildSourceErr)
	}
	if v := strings.TrimSpace(os.Getenv("UT_UPDATE_RELEASES_URL")); v != "" && releasesURL == buildCheckURL() {
		logging.L().Warnf("updates: ignoring UT_UPDATE_RELEASES_URL %q: not an absolute http(s) URL", v)
	}
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("updates.check")
		defer wg.Done()
		select {
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
			return
		}
		for {
			checkOnce(ctx)
			t := time.NewTimer(nextCheckIn(Current()))
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
		}
	}()
}

// nextCheckIn is the wait before the next background check.
func nextCheckIn(st Status) time.Duration {
	if st.NotReady {
		return time.Hour // the missing file usually follows soon (ut-docs#8981)
	}
	return 24 * time.Hour
}

// Enabled reports whether an air-gapped/opted-out install has explicitly
// disabled update checking via UT_UPDATE_CHECK — exported (ut-docs#1165
// review finding N2) so a caller other than Start's own background loop
// (e.g. the setup wizard's step-1 auto-triggered check, which — unlike
// Settings' manual "Check for updates" button — fires without an explicit
// user action and so must honor the same opt-out) can check the same
// decision before making an outbound call.
//
// It is also false on a channel that may not self-update (ADR-0194 §2.3,
// ut-docs#6388: Google Play and App Store builds): no GitHub check is made.
func Enabled() bool { return enabledFromEnv() && buildinfo.CurrentChannel().InAppUpdateAllowed() }

// enabledFromEnv reports whether the background checker should run at all:
// only an explicit falsy UT_UPDATE_CHECK (e.g. "0", "false") disables it;
// unset, truthy, or unparseable values leave it enabled.
func enabledFromEnv() bool {
	if v := os.Getenv("UT_UPDATE_CHECK"); v != "" {
		if on, err := strconv.ParseBool(v); err == nil && !on {
			return false
		}
	}
	return true
}

func checkOnce(ctx context.Context) bool {
	ok := checkRelease(ctx)
	lastCheck.Lock()
	lastCheck.at, lastCheck.ok = time.Now(), ok
	lastCheck.Unlock()
	return ok
}

func checkRelease(ctx context.Context) bool {
	// ADR-0194 §2.3: a store channel never asks GitHub about a newer build
	// (the store updates the app), whoever calls: the daily loop, the
	// Settings button or the wizard. Status stays zero, so no update UI shows.
	if !buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return false
	}
	if releasesURL == "" {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, releasesURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := outboundClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name  string `json:"name"`
			URL   string `json:"browser_download_url"`
			State string `json:"state"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return false
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if latest == "" {
		return false
	}
	notesURL := ""
	for _, a := range rel.Assets {
		if a.Name == NotesAssetName && notesURLAllowed(a.URL) {
			notesURL = a.URL
			break
		}
	}
	newer := Newer(latest, buildinfo.Version)
	safe := SchemaSafe(latest, buildinfo.Version)
	// A file still being uploaded has another state than "uploaded"; a mirror
	// may leave the state out. No list at all (a minimal mirror) says nothing
	// about the files, so such a release is offered as before.
	want := ReleaseFiles(latest)
	noFile := want != nil && len(want) == 0
	ready := true
	if len(want) > 0 && rel.Assets != nil {
		ready = false
		for _, a := range rel.Assets {
			if (a.State == "" || a.State == "uploaded") && slices.Contains(want, a.Name) {
				ready = true
				break
			}
		}
	}
	st := Status{
		Available: newer && safe && ready && !noFile,
		NotReady:  newer && safe && !ready,
		NoFile:    newer && safe && noFile,
		HeldBack:  newer && !safe,
		Latest:    latest,
		URL:       rel.HTMLURL,
		NotesURL:  notesURL,
	}
	state.Store(st)
	runStatusHooks(st)
	return true
}

// ErrNewerData: the target release cannot be shown to carry every migration
// the running build may already have applied to this till's data, so
// installing it could leave the till unable to open its data (ut-docs#6958).
var ErrNewerData = errors.New("this version may be older than this till's data")

// SchemaSafe reports whether installing release target over the running build
// cannot move the database below its applied schema, judged from the version
// strings alone until releases publish their schema (follow-up to
// ut-docs#6958):
//   - running "" or "dev": true (ADR-0178 section 8 keeps a dev build's
//     behaviour);
//   - target carries a pre-release suffix: false;
//   - running is a plain release: true (append-only migrations, ADR-0100,
//     make a newer release a superset);
//   - running has any pre-release suffix (nightly, rc, beta, "0.0.0-6955"):
//     false, since such code can be ahead of any stable release (ADR-0180
//     cuts releases from older green commits and release branches).
func SchemaSafe(target, running string) bool {
	running = strings.TrimPrefix(strings.TrimSpace(running), "v")
	if running == "" || running == "dev" {
		return true
	}
	target = strings.TrimPrefix(strings.TrimSpace(target), "v")
	if _, pre, _ := strings.Cut(stripBuild(target), "-"); pre != "" {
		return false
	}
	_, pre, _ := strings.Cut(stripBuild(running), "-")
	return pre == ""
}

// Newer reports whether version a is newer than b, compared as dotted numeric
// versions. A non-numeric current build (e.g. "dev") is treated as older than
// any real release. A prerelease suffix ("0.22.2-rc1") ranks below the same
// version without one, and prereleases of one version order naturally
// (rc2 < rc10); "+build" metadata never affects the order (ut-docs#2759).
func Newer(a, b string) bool {
	if b == "dev" || b == "" {
		return true
	}
	a, b = stripBuild(a), stripBuild(b)
	aCore, aPre, _ := strings.Cut(a, "-")
	bCore, bPre, _ := strings.Cut(b, "-")
	as, bs := strings.Split(aCore, "."), strings.Split(bCore, ".")
	n := max(len(as), len(bs))
	for i := range n {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(numPrefix(as[i]))
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(numPrefix(bs[i]))
		}
		if ai != bi {
			return ai > bi
		}
	}
	switch {
	case aPre == bPre:
		return false
	case aPre == "":
		return true // a release beats any of its own prereleases
	case bPre == "":
		return false
	}
	return naturalLess(bPre, aPre)
}

func stripBuild(v string) string {
	v, _, _ = strings.Cut(v, "+")
	return v
}

// naturalLess compares prerelease tags piecewise: runs of digits as numbers,
// everything else as text ("rc2" < "rc10", "alpha" < "beta").
func naturalLess(x, y string) bool {
	for x != "" && y != "" {
		xs, xr := splitRun(x)
		ys, yr := splitRun(y)
		xn, xerr := strconv.Atoi(xs)
		yn, yerr := strconv.Atoi(ys)
		switch {
		case xerr == nil && yerr == nil && xn != yn:
			return xn < yn
		case (xerr == nil) != (yerr == nil):
			return xerr == nil // numbers sort before text (as in semver)
		case xs != ys:
			return xs < ys
		}
		x, y = xr, yr
	}
	return x == "" && y != ""
}

// splitRun returns the leading run of s that is all digits or all
// non-digits, and the rest.
func splitRun(s string) (string, string) {
	digit := s[0] >= '0' && s[0] <= '9'
	i := 1
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') == digit {
		i++
	}
	return s[:i], s[i:]
}

func numPrefix(s string) string {
	for i, r := range s {
		if r < '0' || r > '9' {
			return s[:i]
		}
	}
	return s
}
