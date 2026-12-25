// Command play-rollout drives the staged PRODUCTION rollout of a Google Play
// bundle that is already on the internal testing track (ut-docs#6410, epic
// ut-docs#6380, ADR-0194 §2.7; opened by ut-docs#6411).
//
// It never builds, signs or uploads. It moves one versionCode, the exact
// bundle the owner tested on the internal track, through the production
// track with the Play Developer API (Edits):
//
//	start     promote it to production as a staged rollout at -fraction
//	increase  raise the fraction (never lower it; an equal or lower value is refused)
//	halt      stop serving the rollout to new users
//	resume    continue a halted rollout at the fraction it had
//	complete  roll out to everyone
//
// One run is one edit: insert the edit, read the internal and production
// tracks, validate, update the production track with the one release that
// changes (the form Google documents), commit. On any failure, on a dry run
// and when there is nothing to do, the edit is deleted and nothing changes.
// Asking for the state Play is already in succeeds without a commit, except
// `increase` to the current fraction, which is refused like a lower one.
//
// SHUT until the owner opens Google Play: every action, a dry run included,
// is refused before any request is made unless store-release/play.opened
// exists and names its owner-approved card (ut-docs#N), the same switch the
// Microsoft Store and App Store paths use; scripts/ci/guard-store-private.sh
// (rule play-production-switch) checks that this file tests it.
//
// Standard library only. The access token comes from the environment
// (PLAY_ACCESS_TOKEN), goes only to the Play API host in a header, is never
// printed, and redirects are not followed. The switch file, the API host and
// the two track names are constants, not flags.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// openedPath is fixed, not a flag: a workflow edit cannot point the switch at
// some other file (guard rule play-production-switch checks it by name).
const openedPath = "store-release/play.opened"

const apiBase = "https://androidpublisher.googleapis.com"

// The two tracks this program touches. The internal track is only READ. The
// production lines carry the store guard marker (scripts/ci/guard-store-private.sh,
// rule play-track) because this is the one path that can reach the public; it
// stays shut until the owner's opening file exists (checkOpened).
const (
	pathInternalTrack   = "/tracks/internal"
	pathProductionTrack = "/tracks/production" // store-release:allow ut-docs#6411
	nameInternal        = "internal"
	nameProduction      = "production" // store-release:allow ut-docs#6411
)

const (
	actStart    = "start"
	actIncrease = "increase"
	actHalt     = "halt"
	actResume   = "resume"
	actComplete = "complete"
)

const (
	stInProgress = "inProgress"
	stHalted     = "halted"
	stCompleted  = "completed"
)

// fractions is the allow-list of rollout steps (plan §3: 5 → 20 → 50 → 100 %;
// 100 % is `complete`). Keyed by the exact text the workflow input offers.
var fractions = map[string]float64{"0.05": 0.05, "0.2": 0.2, "0.5": 0.5}

// maxVersionCode is Google Play's upper bound for a versionCode.
const maxVersionCode = 2100000000

type config struct {
	Package     string
	VersionCode int64
	VersionName string
	Action      string
	Fraction    float64 // start / increase only
	DryRun      bool
	OpenedPath  string
}

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, func(token string) *client { return newClient(apiBase, token) }, openedPath, os.Stdout, os.Stderr))
}

// realMain is main with its surroundings passed in, so the tests run the whole
// program against a local fake. The API host and the switch file are not
// reachable from args or the environment.
func realMain(args []string, getenv func(string) string, mk func(token string) *client, opened string, stdout, stderr io.Writer) int {
	fail := func(code int, err error) int {
		_, _ = fmt.Fprintf(stderr, "::error::play-rollout: %v\n", err)
		return code
	}
	fs := flag.NewFlagSet("play-rollout", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pkg := fs.String("package", "", "application id")
	code := fs.String("version-code", "", "Play versionCode (base*10+5) to roll out")
	name := fs.String("version-name", "", "release version X.Y.Z the versionCode belongs to")
	action := fs.String("action", "", "start | increase | halt | resume | complete")
	fraction := fs.String("fraction", "", "0.05 | 0.2 | 0.5 (start and increase)")
	dry := fs.Bool("dry-run", true, "read and validate only: print the plan, change nothing")
	// -preflight only ever does LESS: the checks below without a token, then stop.
	// The workflow runs it before the Google login (no token while shut or on bad input).
	preflight := fs.Bool("preflight", false, "check the switch file and the inputs, need no token, send nothing")
	if err := fs.Parse(args); err != nil {
		return fail(2, fmt.Errorf("bad arguments: %v", err))
	}
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	cfg := config{Package: *pkg, VersionName: *name, Action: *action, DryRun: *dry, OpenedPath: opened}
	// Shut first: nothing else is looked at while the store is not opened.
	if _, err := checkOpened(cfg.OpenedPath); err != nil {
		return fail(1, err)
	}
	vc, err := strconv.ParseInt(*code, 10, 64)
	if err != nil {
		return fail(2, fmt.Errorf("-version-code %q is not a number", *code))
	}
	cfg.VersionCode = vc
	if cfg.Action == actStart || cfg.Action == actIncrease {
		f, ok := fractions[*fraction]
		if !ok {
			return fail(2, fmt.Errorf("-fraction %q is not one of 0.05, 0.2, 0.5", *fraction))
		}
		cfg.Fraction = f
	}
	if err := validate(cfg); err != nil {
		return fail(2, err)
	}
	if *preflight {
		_, _ = fmt.Fprintf(stdout, "preflight ok: %s %s (versionCode %d); Google Play is opened\n", cfg.Action, cfg.VersionName, cfg.VersionCode)
		return 0
	}
	token := getenv("PLAY_ACCESS_TOKEN")
	if token == "" {
		return fail(2, errors.New("PLAY_ACCESS_TOKEN is not set"))
	}
	if err := run(context.Background(), cfg, mk(token), stdout); err != nil {
		return fail(1, err)
	}
	return 0
}

var (
	cardRE    = regexp.MustCompile(`ut-docs#[0-9]+`)
	packageRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
	versionRE = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)$`)
)

// checkOpened refuses every action until the owner's opening file exists and
// names its card. It runs before any API call and returns the card.
func checkOpened(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("Google Play production is not opened: store-release/play.opened is missing (the owner's opening card ut-docs#6411 adds it); nothing was sent to Google Play")
	}
	card := cardRE.Find(b)
	if card == nil {
		return "", errors.New("store-release/play.opened must name its owner-approved card (ut-docs#N); nothing was sent to Google Play")
	}
	return string(card), nil
}

// validate checks the inputs without any request.
func validate(cfg config) error {
	switch cfg.Action {
	case actStart, actIncrease:
		ok := false
		for _, f := range fractions {
			ok = ok || f == cfg.Fraction
		}
		if !ok {
			return fmt.Errorf("fraction %v is not one of 0.05, 0.2, 0.5", cfg.Fraction)
		}
	case actHalt, actResume, actComplete:
	default:
		return fmt.Errorf("-action %q is not one of start, increase, halt, resume, complete", cfg.Action)
	}
	if !packageRE.MatchString(cfg.Package) {
		return fmt.Errorf("-package %q is not an application id", cfg.Package)
	}
	if cfg.VersionCode <= 0 || cfg.VersionCode > maxVersionCode || cfg.VersionCode%10 != 5 {
		return fmt.Errorf("-version-code %d is not a Play bundle code (base*10+5, at most %d)", cfg.VersionCode, maxVersionCode)
	}
	// The version and its code must name the same release (the workflow derives
	// the code with scripts/ci/play-version-code.sh; this is the second opinion).
	m := versionRE.FindStringSubmatch(cfg.VersionName)
	if m == nil {
		return fmt.Errorf("-version-name %q is not X.Y.Z", cfg.VersionName)
	}
	ma, _ := strconv.ParseInt(m[1], 10, 64)
	mi, _ := strconv.ParseInt(m[2], 10, 64)
	pa, _ := strconv.ParseInt(m[3], 10, 64)
	if ma > 209 || mi > 999 || pa > 999 || (ma*1000000+mi*1000+pa)*10+5 != cfg.VersionCode {
		return fmt.Errorf("-version-name %s does not belong to -version-code %d", cfg.VersionName, cfg.VersionCode)
	}
	return nil
}

// --- Play Developer API client ------------------------------------------------

type client struct {
	base  string
	token string
	http  *http.Client
	sleep func(time.Duration)
}

func newClient(base, token string) *client {
	return &client{base: base, token: token, sleep: time.Sleep, http: &http.Client{
		Timeout: 60 * time.Second,
		// Never follow a redirect: the token must not travel to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type apiError struct {
	Method, Path string
	Status       int
	Msg          string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Msg)
}

// do sends one request. GETs retry 429 / 5xx / network errors; writes never
// retry (a repeated update or commit could act twice).
func (c *client) do(ctx context.Context, method, path string, body any, into any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	attempts := 1
	if method == http.MethodGet {
		attempts = 3
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			c.sleep(time.Duration(i) * 5 * time.Second)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("%s %s: bad request", method, path)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("%s %s: %s", method, path, c.clean(err.Error()))
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("%s %s: %s", method, path, c.clean(err.Error()))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			lastErr = &apiError{Method: method, Path: path, Status: resp.StatusCode, Msg: c.clean(string(b))}
			if method == http.MethodGet && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) {
				continue
			}
			return lastErr
		}
		if into != nil && len(bytes.TrimSpace(b)) > 0 {
			if err := json.Unmarshal(b, into); err != nil {
				return fmt.Errorf("%s %s: the answer is not JSON", method, path)
			}
		}
		return nil
	}
	return lastErr
}

// clean makes API text safe for a log line: one line, capped, and never the
// token, even if the other side echoes it back.
func (c *client) clean(s string) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, c.token, "[token]")), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// --- releases --------------------------------------------------------------------

// release is one entry of a Play track, kept as decoded JSON so that fields
// this program does not know (release notes, country targeting, priority)
// survive an update unchanged.
type release map[string]any

type trackDoc struct {
	Track    string    `json:"track"`
	Releases []release `json:"releases"`
}

func (r release) status() string { s, _ := r["status"].(string); return s }

func (r release) has(code int64) bool {
	l, _ := r["versionCodes"].([]any)
	for _, v := range l {
		if s, ok := v.(string); ok && s == strconv.FormatInt(code, 10) {
			return true
		}
	}
	return false
}

func (r release) maxCode() int64 {
	var m int64
	l, _ := r["versionCodes"].([]any)
	for _, v := range l {
		s, _ := v.(string)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > m {
			m = n
		}
	}
	return m
}

// fraction is the staged-rollout fraction, if Play reports a usable one.
func (r release) fraction() (float64, bool) {
	f, ok := r["userFraction"].(float64)
	return f, ok && f > 0 && f < 1
}

func (r release) clone() release {
	n := release{}
	for k, v := range r {
		n[k] = v
	}
	return n
}

func find(rels []release, code int64) release {
	for _, r := range rels {
		if r.has(code) {
			return r
		}
	}
	return nil
}

func pct(f float64) string { return strconv.FormatFloat(math.Round(f*10000)/100, 'f', -1, 64) + "%" }

// describe renders a track's releases for the summary, newest code first.
func describe(rels []release) string {
	if len(rels) == 0 {
		return "no release"
	}
	sorted := append([]release(nil), rels...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].maxCode() > sorted[j].maxCode() })
	var parts []string
	for _, r := range sorted {
		s := fmt.Sprintf("versionCode %d %s", r.maxCode(), r.status())
		if f, ok := r.fraction(); ok {
			s += " at " + pct(f)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// decide is the whole policy, with no I/O: given the two tracks it returns the
// release to write, or noop (Play is already in the requested state), or the
// reason the action is refused.
func decide(cfg config, internal, production []release) (next release, what string, noop bool, err error) {
	vc := cfg.VersionCode
	cur := find(production, vc)
	refuse := func(format string, a ...any) (release, string, bool, error) {
		return nil, "", false, fmt.Errorf("refused: "+format, a...)
	}
	noRollout := func() (release, string, bool, error) {
		return refuse("there is no rollout of versionCode %d in production (production has %s)", vc, describe(production))
	}
	curFraction := func() string {
		if f, ok := cur.fraction(); ok {
			return pct(f)
		}
		return "an unknown fraction"
	}
	// A state this program does not handle (a draft made in Play Console, an unknown status).
	other := func() (release, string, bool, error) {
		return refuse("versionCode %d is in production as a %q release (a draft is finished or discarded in Play Console)", vc, cur.status())
	}

	switch cfg.Action {
	case actStart:
		if cur != nil {
			switch cur.status() {
			case stInProgress:
				if f, ok := cur.fraction(); ok && same(f, cfg.Fraction) {
					return nil, fmt.Sprintf("versionCode %d is already rolling out at %s", vc, pct(f)), true, nil
				}
				return refuse("versionCode %d is already rolling out at %s; use increase", vc, curFraction())
			case stHalted:
				return refuse("versionCode %d is halted at %s; use resume", vc, curFraction())
			case stCompleted:
				return refuse("versionCode %d is already fully rolled out", vc)
			}
			return other()
		}
		var src release
		for _, r := range internal {
			if r.has(vc) && r.status() == stCompleted {
				src = r
			}
		}
		if src == nil {
			return refuse("versionCode %d is not on the internal track (internal has %s); upload it with play-publish and test it first", vc, describe(internal))
		}
		var newest int64
		for _, r := range production {
			if r.status() != stCompleted {
				return refuse("another release is open in production (versionCode %d, %s); finish it first (complete it, or close it in Play Console)", r.maxCode(), r.status())
			}
			if m := r.maxCode(); m > newest {
				newest = m
			}
		}
		if newest == 0 {
			return refuse("this would be the first production release: Google Play allows a staged rollout only for an update; the owner publishes the first production release in Play Console")
		}
		if newest >= vc {
			return refuse("versionCode %d is not newer than production's %d", vc, newest)
		}
		next = release{"versionCodes": []any{strconv.FormatInt(vc, 10)}, "status": stInProgress, "userFraction": cfg.Fraction}
		next["name"] = cfg.VersionName
		if n, _ := src["name"].(string); n != "" {
			next["name"] = n
		}
		if notes, ok := src["releaseNotes"]; ok {
			next["releaseNotes"] = notes
		}
		return next, fmt.Sprintf("start the staged rollout of versionCode %d at %s", vc, pct(cfg.Fraction)), false, nil

	case actIncrease:
		if cur == nil {
			return noRollout()
		}
		switch cur.status() {
		case stInProgress:
			f, ok := cur.fraction()
			if ok && (cfg.Fraction < f || same(f, cfg.Fraction)) {
				return refuse("%s is not higher than the current %s (a rollout is never lowered)", pct(cfg.Fraction), pct(f))
			}
			next = cur.clone()
			next["userFraction"] = cfg.Fraction
			return next, fmt.Sprintf("increase the rollout of versionCode %d from %s to %s", vc, curFraction(), pct(cfg.Fraction)), false, nil
		case stHalted:
			return refuse("versionCode %d is halted at %s; use resume first", vc, curFraction())
		case stCompleted:
			return refuse("versionCode %d is already fully rolled out", vc)
		}
		return other()

	case actHalt:
		if cur == nil {
			return noRollout()
		}
		switch cur.status() {
		case stInProgress:
			next = cur.clone()
			next["status"] = stHalted
			return next, fmt.Sprintf("halt the rollout of versionCode %d (it was at %s)", vc, curFraction()), false, nil
		case stHalted:
			return nil, fmt.Sprintf("versionCode %d is already halted", vc), true, nil
		case stCompleted:
			return refuse("versionCode %d is fully rolled out; a completed release is halted in Play Console, not here", vc)
		}
		return other()

	case actResume:
		if cur == nil {
			return noRollout()
		}
		switch cur.status() {
		case stHalted:
			if _, ok := cur.fraction(); !ok {
				return refuse("Play reports no rollout fraction for the halted versionCode %d; resume it in Play Console", vc)
			}
			next = cur.clone()
			next["status"] = stInProgress
			return next, fmt.Sprintf("resume the rollout of versionCode %d at %s", vc, curFraction()), false, nil
		case stInProgress:
			return nil, fmt.Sprintf("versionCode %d is already rolling out at %s", vc, curFraction()), true, nil
		case stCompleted:
			return refuse("versionCode %d is already fully rolled out", vc)
		}
		return other()

	case actComplete:
		if cur == nil {
			return noRollout()
		}
		switch cur.status() {
		case stInProgress:
			next = cur.clone()
			next["status"] = stCompleted
			delete(next, "userFraction")
			return next, fmt.Sprintf("complete the rollout of versionCode %d (from %s to everyone)", vc, curFraction()), false, nil
		case stCompleted:
			return nil, fmt.Sprintf("versionCode %d is already fully rolled out", vc), true, nil
		case stHalted:
			return refuse("versionCode %d is halted at %s; use resume first", vc, curFraction())
		}
		return other()
	}
	return refuse("unknown action %q", cfg.Action)
}

func same(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// --- one run = one edit -------------------------------------------------------------

func run(ctx context.Context, cfg config, c *client, out io.Writer) (err error) {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	card, err := checkOpened(cfg.OpenedPath)
	if err != nil {
		return err
	}
	if err := validate(cfg); err != nil {
		return err
	}
	mode := ""
	if cfg.DryRun {
		mode = ", dry run"
	}
	say("### Google Play production: %s %s (versionCode %d)%s", cfg.Action, cfg.VersionName, cfg.VersionCode, mode)
	say("- opened by %s (%s)", card, openedPath)

	app := "/androidpublisher/v3/applications/" + cfg.Package
	var edit struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, app+"/edits", struct{}{}, &edit); err != nil {
		return err
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(edit.ID) {
		return errors.New("Google Play returned no usable edit id")
	}
	editPath := app + "/edits/" + edit.ID
	committed := false
	// Whatever happens below, an edit that was not committed is thrown away.
	defer func() {
		if committed {
			return
		}
		if derr := c.do(context.WithoutCancel(ctx), http.MethodDelete, editPath, nil, nil); derr != nil {
			say("- ::warning::the unused edit could not be deleted (it expires by itself): %v", derr)
		}
	}()

	var internal, production trackDoc
	if err := c.do(ctx, http.MethodGet, editPath+pathInternalTrack, nil, &internal); err != nil {
		return err
	}
	if internal.Track != nameInternal {
		return fmt.Errorf("refused: Google Play answered for track %q when asked for the internal one", internal.Track)
	}
	err = c.do(ctx, http.MethodGet, editPath+pathProductionTrack, nil, &production) // store-release:allow ut-docs#6411
	var ae *apiError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		// No production track yet is the same as an empty one: every action is then refused below.
		production = trackDoc{}
	case err != nil:
		return err
	case production.Track != nameProduction:
		return fmt.Errorf("refused: Google Play answered for track %q when asked for the production one", production.Track)
	}
	say("- internal testing has %s", describe(internal.Releases))
	say("- production before has %s", describe(production.Releases))

	next, what, noop, err := decide(cfg, internal.Releases, production.Releases)
	if err != nil {
		return err
	}
	if noop {
		say("- nothing to do: %s; no change was committed", what)
		return nil
	}
	if cfg.DryRun {
		say("- dry run: would %s; nothing was changed", what)
		return nil
	}
	update := trackDoc{Track: nameProduction, Releases: []release{next}}                         // store-release:allow ut-docs#6411
	if err := c.do(ctx, http.MethodPut, editPath+pathProductionTrack, update, nil); err != nil { // store-release:allow ut-docs#6411
		return err
	}
	if err := c.do(ctx, http.MethodPost, editPath+":commit", nil, nil); err != nil {
		return err
	}
	committed = true
	say("- committed edit %s: %s", edit.ID, what)
	return nil
}
