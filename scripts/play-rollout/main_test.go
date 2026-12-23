package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testToken = "ya29.SECRET-TOKEN-VALUE"
	testPkg   = "com.example.app"
	appPath   = "/androidpublisher/v3/applications/" + testPkg
	// 0.45.0 -> base 45000 -> play versionCode 450005; the release before it.
	vcNew = 450005
	vcOld = 440005
)

// fakePlay is a local stand-in for the Play Developer API (Edits). No
// network: httptest on 127.0.0.1. It records every request, checks the bearer
// token, and applies a track update only when the edit is committed.
type fakePlay struct {
	t          *testing.T
	internal   string // JSON of the internal track's releases array
	production string // JSON of the production track's releases array; "404" = the API answers 404
	failOn     string // "METHOD suffix": that request answers HTTP 500
	dropOn     string // "METHOD suffix": that request's connection is closed with no answer (a network error)
	redirectTo string // when set, every request is redirected there
	calls      []string
	putBody    string
	noAuth     int
	committed  bool
	srv        *httptest.Server
}

func newFake(t *testing.T, internal, production string) *fakePlay {
	t.Helper()
	f := &fakePlay{t: t, internal: internal, production: production}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePlay) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p := strings.TrimPrefix(r.URL.Path, appPath)
	key := r.Method + " " + p
	f.calls = append(f.calls, key)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		f.noAuth++
	}
	if f.redirectTo != "" {
		http.Redirect(w, r, f.redirectTo+r.URL.Path, http.StatusFound)
		return
	}
	if !strings.HasPrefix(r.URL.Path, appPath) {
		http.Error(w, `{"error":{"message":"wrong package path"}}`, http.StatusNotFound)
		return
	}
	if f.dropOn != "" && key == f.dropOn {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
	}
	if f.failOn != "" && key == f.failOn {
		http.Error(w, `{"error":{"code":500,"message":"backend exploded"}}`, http.StatusInternalServerError)
		return
	}
	write := func(v string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v))
	}
	switch key {
	case "POST /edits":
		write(`{"id":"e1","expiryTimeSeconds":"1"}`)
	case "GET /edits/e1/tracks/internal":
		write(`{"track":"internal","releases":` + f.internal + `}`)
	case "GET /edits/e1/tracks/production":
		if f.production == "404" {
			http.Error(w, `{"error":{"code":404,"message":"Track not found"}}`, http.StatusNotFound)
			return
		}
		write(`{"track":"production","releases":` + f.production + `}`)
	case "PUT /edits/e1/tracks/production":
		f.putBody = string(body)
		write(string(body))
	case "POST /edits/e1:commit":
		f.committed = true
		write(`{"id":"e1"}`)
	case "DELETE /edits/e1":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"error":{"message":"no route `+key+`"}}`, http.StatusNotFound)
	}
}

func (f *fakePlay) client() *client {
	c := newClient(f.srv.URL, testToken)
	c.sleep = func(time.Duration) {}
	return c
}

func (f *fakePlay) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// put decodes the one track update the run sent.
func (f *fakePlay) put(t *testing.T) map[string]any {
	t.Helper()
	if f.putBody == "" {
		t.Fatalf("no track update was sent; calls: %v", f.calls)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(f.putBody), &m); err != nil {
		t.Fatalf("track update is not JSON: %v", err)
	}
	return m
}

func openedFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "play.opened")
	if content != "" {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

const (
	internalHasNew = `[{"name":"0.45.0","versionCodes":["450005"],"status":"completed","releaseNotes":[{"language":"en-GB","text":"Fixes."}]}]`
	prodOldOnly    = `[{"name":"0.44.0","versionCodes":["440005"],"status":"completed"}]`
	prodNewAt5     = `[{"name":"0.45.0","versionCodes":["450005"],"status":"inProgress","userFraction":0.05,"releaseNotes":[{"language":"en-GB","text":"Fixes."}],"inAppUpdatePriority":2},{"name":"0.44.0","versionCodes":["440005"],"status":"completed"}]`
	prodNewAt20    = `[{"name":"0.45.0","versionCodes":["450005"],"status":"inProgress","userFraction":0.2},{"name":"0.44.0","versionCodes":["440005"],"status":"completed"}]`
	prodNewHalted  = `[{"name":"0.45.0","versionCodes":["450005"],"status":"halted","userFraction":0.2},{"name":"0.44.0","versionCodes":["440005"],"status":"completed"}]`
	prodNewDone    = `[{"name":"0.45.0","versionCodes":["450005"],"status":"completed"}]`
)

func cfgFor(t *testing.T, action string, fraction float64) config {
	return config{Package: testPkg, VersionCode: vcNew, VersionName: "0.45.0", Action: action, Fraction: fraction,
		OpenedPath: openedFile(t, "ut-docs#6411\n")}
}

// do runs one action against the fake and returns the summary text and error.
func do(t *testing.T, f *fakePlay, cfg config) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(context.Background(), cfg, f.client(), &out)
	if strings.Contains(out.String(), testToken) || (err != nil && strings.Contains(err.Error(), testToken)) {
		t.Fatalf("the access token leaked into the output or the error")
	}
	if f.noAuth != 0 {
		t.Fatalf("%d request(s) carried no bearer token", f.noAuth)
	}
	return out.String(), err
}

// wantChange asserts the run updated the production track once and committed.
func wantChange(t *testing.T, f *fakePlay, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"POST /edits", "GET /edits/e1/tracks/internal", "GET /edits/e1/tracks/production", "PUT /edits/e1/tracks/production", "POST /edits/e1:commit"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %v\nwant    %v", f.calls, want)
	}
	m := f.put(t)
	if m["track"] != "production" {
		t.Fatalf("track in the update = %v", m["track"])
	}
	rels, _ := m["releases"].([]any)
	if len(rels) != 1 {
		t.Fatalf("the update must carry exactly the one release it changes (Google's documented form), got %d", len(rels))
	}
	rel, _ := rels[0].(map[string]any)
	if !reflect.DeepEqual(rel["versionCodes"], []any{"450005"}) {
		t.Fatalf("versionCodes = %v", rel["versionCodes"])
	}
	return rel
}

// wantNoWrite asserts nothing was updated or committed and the edit was thrown away.
func wantNoWrite(t *testing.T, f *fakePlay) {
	t.Helper()
	if f.count("PUT ") != 0 || f.committed || f.count("POST /edits/e1:commit") != 0 {
		t.Fatalf("a write reached Play: %v", f.calls)
	}
	if f.count("POST /edits") == 1 && f.count("DELETE /edits/e1") != 1 {
		t.Fatalf("the edit was opened but not deleted: %v", f.calls)
	}
}

func wantRefused(t *testing.T, f *fakePlay, err error, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a refusal containing %q, got success; calls %v", text, f.calls)
	}
	if !strings.Contains(err.Error(), text) {
		t.Fatalf("refusal = %q, want it to contain %q", err.Error(), text)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Fatalf("a refusal is one line, got %q", err.Error())
	}
	wantNoWrite(t, f)
}

// --- shut until the owner opens Play ----------------------------------------

// Dark-ship proof: without store-release/play.opened every action exits
// non-zero with one clear line and makes zero HTTP requests.
func TestShut_NoOpenedFile_EveryActionRefusedWithZeroRequests(t *testing.T) {
	for _, action := range []string{"start", "increase", "halt", "resume", "complete"} {
		for _, dry := range []string{"true", "false"} {
			f := newFake(t, internalHasNew, prodOldOnly)
			var stdout, stderr bytes.Buffer
			missing := filepath.Join(t.TempDir(), "play.opened")
			code := realMain([]string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", action, "-fraction", "0.05", "-dry-run=" + dry},
				func(k string) string { return map[string]string{"PLAY_ACCESS_TOKEN": testToken}[k] },
				func(string) *client { return f.client() }, missing, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("%s dry=%s: exit 0 while the store is shut", action, dry)
			}
			if len(f.calls) != 0 {
				t.Fatalf("%s dry=%s: %d HTTP request(s) while the store is shut: %v", action, dry, len(f.calls), f.calls)
			}
			if stdout.Len() != 0 {
				t.Fatalf("%s: stdout must stay empty on a refusal, got %q", action, stdout.String())
			}
			line := strings.TrimRight(stderr.String(), "\n")
			if strings.Contains(line, "\n") || !strings.HasPrefix(line, "::error::") ||
				!strings.Contains(line, "Google Play production is not opened") || !strings.Contains(line, "store-release/play.opened") || !strings.Contains(line, "ut-docs#6411") {
				t.Fatalf("%s: want one clear ::error:: line naming the missing file and its card, got %q", action, stderr.String())
			}
			if strings.Contains(stderr.String(), testToken) {
				t.Fatal("token in the refusal")
			}
		}
	}
}

func TestShut_OpenedFileWithoutCardRefused(t *testing.T) {
	for _, content := range []string{"opened by the owner\n", "ut-docs#\n", "#6411\n"} {
		f := newFake(t, internalHasNew, prodOldOnly)
		cfg := cfgFor(t, "start", 0.05)
		cfg.OpenedPath = openedFile(t, content)
		_, err := do(t, f, cfg)
		if err == nil || !strings.Contains(err.Error(), "must name its owner-approved card") {
			t.Fatalf("content %q: err = %v", content, err)
		}
		if len(f.calls) != 0 {
			t.Fatalf("content %q: requests were made: %v", content, f.calls)
		}
	}
}

// The switch path is a constant of the program, not a flag or an env var.
func TestOpenedPathAndHostAreConstants(t *testing.T) {
	if openedPath != "store-release/play.opened" {
		t.Fatalf("openedPath = %q", openedPath)
	}
	if apiBase != "https://androidpublisher.googleapis.com" {
		t.Fatalf("apiBase = %q", apiBase)
	}
	f := newFake(t, internalHasNew, prodOldOnly)
	var stdout, stderr bytes.Buffer
	for _, extra := range [][]string{{"-opened", "/dev/null"}, {"-opened-path", "x"}, {"-api-base", "http://127.0.0.1:1"}, {"-base", "x"}, {"-track", "beta"}, {"-token", "x"}} {
		args := append([]string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", "start", "-fraction", "0.05"}, extra...)
		if code := realMain(args, func(string) string { return testToken }, func(string) *client { return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr); code == 0 {
			t.Fatalf("flag %v accepted: the switch file, API host, track and token must not be settable", extra)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("requests made with an unknown flag: %v", f.calls)
	}
}

// --- input validation (before any request) -----------------------------------

func TestInputsRefusedBeforeAnyRequest(t *testing.T) {
	base := map[string]string{"-package": testPkg, "-version-code": "450005", "-version-name": "0.45.0", "-action": "start", "-fraction": "0.05"}
	cases := []struct{ flag, value, want string }{
		{"-action", "none", "action"},
		{"-action", "promote", "action"},
		{"-action", "", "action"},
		{"-action", "START", "action"},
		{"-fraction", "0.1", "fraction"},
		{"-fraction", "1", "fraction"},
		{"-fraction", "0", "fraction"},
		{"-fraction", "0.050", "fraction"},
		{"-fraction", "", "fraction"},
		{"-fraction", "5", "fraction"},
		{"-version-code", "0", "version-code"},
		{"-version-code", "450000", "version-code"}, // a sideload code (suffix 0), never a Play bundle
		{"-version-code", "2100000005", "version-code"},
		{"-version-code", "-5", "version-code"},
		{"-package", "com/example", "package"},
		{"-package", "", "package"},
		{"-version-name", "0.45", "version-name"},
		{"-version-name", "0.45.1", "version-name"}, // names another versionCode than -version-code
	}
	for _, tc := range cases {
		f := newFake(t, internalHasNew, prodOldOnly)
		var args []string
		for k, v := range base {
			if k == tc.flag {
				v = tc.value
			}
			args = append(args, k, v)
		}
		var stdout, stderr bytes.Buffer
		code := realMain(args, func(string) string { return testToken }, func(string) *client { return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr)
		if code == 0 || len(f.calls) != 0 {
			t.Fatalf("%s=%q: exit %d, %d request(s)", tc.flag, tc.value, code, len(f.calls))
		}
		if !strings.Contains(stderr.String(), tc.want) {
			t.Fatalf("%s=%q: message %q does not name %q", tc.flag, tc.value, stderr.String(), tc.want)
		}
	}
	// no token: refused, no request, and the message does not print an env dump
	f := newFake(t, internalHasNew, prodOldOnly)
	var stdout, stderr bytes.Buffer
	code := realMain([]string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", "start", "-fraction", "0.05"},
		func(string) string { return "" }, func(string) *client { return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr)
	if code == 0 || len(f.calls) != 0 || !strings.Contains(stderr.String(), "PLAY_ACCESS_TOKEN") {
		t.Fatalf("missing token: exit %d, calls %v, stderr %q", code, f.calls, stderr.String())
	}
}

// -preflight runs every check that needs no Google token (the switch file, the
// inputs) and stops there. The workflow runs it BEFORE the Google login, so a
// shut store or a bad dispatch never even obtains a production token.
func TestPreflight_ChecksWithoutTokenAndSendsNothing(t *testing.T) {
	args := []string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", "start", "-fraction", "0.05", "-dry-run=false", "-preflight"}
	noToken := func(string) string { return "" }
	// Shut: refused, zero requests.
	f := newFake(t, internalHasNew, prodOldOnly)
	var stdout, stderr bytes.Buffer
	if code := realMain(args, noToken, func(string) *client { return f.client() }, filepath.Join(t.TempDir(), "play.opened"), &stdout, &stderr); code == 0 {
		t.Fatalf("preflight passed while the store is shut")
	}
	if !strings.Contains(stderr.String(), "not opened") || len(f.calls) != 0 {
		t.Fatalf("preflight shut: stderr %q, calls %v", stderr.String(), f.calls)
	}
	// Bad input (an API dispatch can send any string): refused before the login.
	stderr.Reset()
	bad := append([]string(nil), args...)
	bad[7] = "promote"
	if code := realMain(bad, noToken, func(string) *client { return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "action") {
		t.Fatalf("preflight accepted action promote: exit %d, %q", code, stderr.String())
	}
	// Opened and valid: exit 0 with NO token in the environment, no client built, no request.
	stdout.Reset()
	stderr.Reset()
	built := false
	code := realMain(args, noToken, func(string) *client { built = true; return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr)
	if code != 0 || built || len(f.calls) != 0 {
		t.Fatalf("preflight opened: exit %d, client built %v, calls %v, stderr %q", code, built, f.calls, stderr.String())
	}
}

// halt / resume / complete take no fraction: whatever the workflow passes is ignored.
func TestFractionIgnoredWhereItHasNoMeaning(t *testing.T) {
	f := newFake(t, internalHasNew, prodNewAt20)
	var stdout, stderr bytes.Buffer
	code := realMain([]string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", "halt", "-fraction", "0.05", "-dry-run=false"},
		func(string) string { return testToken }, func(string) *client { return f.client() }, openedFile(t, "ut-docs#6411"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("halt: exit %d: %s", code, stderr.String())
	}
	rel := f.put(t)["releases"].([]any)[0].(map[string]any)
	if rel["status"] != "halted" || rel["userFraction"] != 0.2 {
		t.Fatalf("halt must keep the rollout's own fraction, got %v", rel)
	}
}

// --- start ---------------------------------------------------------------------

func TestStart_PromotesTheInternalBundleAsStagedRollout(t *testing.T) {
	for _, fr := range []float64{0.05, 0.2, 0.5} {
		f := newFake(t, internalHasNew, prodOldOnly)
		out, err := do(t, f, cfgFor(t, "start", fr))
		rel := wantChange(t, f, err)
		if rel["status"] != "inProgress" || rel["userFraction"] != fr {
			t.Fatalf("fraction %v: release = %v", fr, rel)
		}
		// the tested release is promoted as it is: its name and notes come from the internal track
		if rel["name"] != "0.45.0" || !reflect.DeepEqual(rel["releaseNotes"], []any{map[string]any{"language": "en-GB", "text": "Fixes."}}) {
			t.Fatalf("name / notes not taken from the internal release: %v", rel)
		}
		if !strings.Contains(out, "450005") || !strings.Contains(out, "committed") {
			t.Fatalf("summary = %q", out)
		}
	}
}

func TestStart_Refusals(t *testing.T) {
	cases := []struct{ name, internal, production, want string }{
		{"not on the internal track", `[{"name":"0.46.0","versionCodes":["460005"],"status":"completed"}]`, prodOldOnly, "is not on the internal track"},
		{"internal track empty", `[]`, prodOldOnly, "is not on the internal track"},
		{"only a draft on internal", `[{"versionCodes":["450005"],"status":"draft"}]`, prodOldOnly, "is not on the internal track"},
		{"first production release", internalHasNew, `[]`, "first production release"},
		{"production track answers 404", internalHasNew, "404", "first production release"},
		{"production already has a newer release", internalHasNew, `[{"versionCodes":["460005"],"status":"completed"}]`, "not newer"},
		{"another rollout in progress", internalHasNew, `[{"versionCodes":["445005"],"status":"inProgress","userFraction":0.2},{"versionCodes":["440005"],"status":"completed"}]`, "another release is open"},
		{"another rollout halted", internalHasNew, `[{"versionCodes":["445005"],"status":"halted","userFraction":0.2},{"versionCodes":["440005"],"status":"completed"}]`, "another release is open"},
		{"a draft is open in the console", internalHasNew, `[{"versionCodes":["445005"],"status":"draft"},{"versionCodes":["440005"],"status":"completed"}]`, "another release is open"},
		{"already rolling out at another fraction", internalHasNew, prodNewAt20, "use increase"},
		{"already halted", internalHasNew, prodNewHalted, "use resume"},
		{"already fully rolled out", internalHasNew, prodNewDone, "already fully rolled out"},
	}
	for _, tc := range cases {
		f := newFake(t, tc.internal, tc.production)
		_, err := do(t, f, cfgFor(t, "start", 0.05))
		t.Run(tc.name, func(t *testing.T) { wantRefused(t, f, err, tc.want) })
	}
}

// --- increase --------------------------------------------------------------------

func TestIncrease_RaisesTheFractionAndKeepsTheRelease(t *testing.T) {
	f := newFake(t, `[]`, prodNewAt5) // a newer build may have replaced it on internal meanwhile: not needed after start
	_, err := do(t, f, cfgFor(t, "increase", 0.2))
	rel := wantChange(t, f, err)
	if rel["status"] != "inProgress" || rel["userFraction"] != 0.2 {
		t.Fatalf("release = %v", rel)
	}
	if rel["name"] != "0.45.0" || rel["inAppUpdatePriority"] != float64(2) || rel["releaseNotes"] == nil {
		t.Fatalf("fields of the existing release were dropped: %v", rel)
	}
}

func TestIncrease_Refusals(t *testing.T) {
	cases := []struct {
		name, production string
		fraction         float64
		want             string
	}{
		{"equal", prodNewAt20, 0.2, "not higher"},
		{"lower", prodNewAt20, 0.05, "not higher"},
		{"halted", prodNewHalted, 0.5, "use resume"},
		{"completed", prodNewDone, 0.5, "already fully rolled out"},
		{"no rollout", prodOldOnly, 0.2, "no rollout of versionCode 450005"},
		{"rollout of another versionCode", `[{"versionCodes":["460005"],"status":"inProgress","userFraction":0.05},{"versionCodes":["440005"],"status":"completed"}]`, 0.2, "no rollout of versionCode 450005"},
	}
	for _, tc := range cases {
		f := newFake(t, internalHasNew, tc.production)
		_, err := do(t, f, cfgFor(t, "increase", tc.fraction))
		t.Run(tc.name, func(t *testing.T) { wantRefused(t, f, err, tc.want) })
	}
}

// --- halt / resume / complete ------------------------------------------------------

func TestHalt_Resume_Complete(t *testing.T) {
	f := newFake(t, internalHasNew, prodNewAt20)
	_, err := do(t, f, cfgFor(t, "halt", 0))
	rel := wantChange(t, f, err)
	if rel["status"] != "halted" || rel["userFraction"] != 0.2 {
		t.Fatalf("halt: %v", rel)
	}

	f = newFake(t, internalHasNew, prodNewHalted)
	_, err = do(t, f, cfgFor(t, "resume", 0))
	rel = wantChange(t, f, err)
	if rel["status"] != "inProgress" || rel["userFraction"] != 0.2 {
		t.Fatalf("resume must return to the same fraction: %v", rel)
	}

	f = newFake(t, internalHasNew, prodNewAt5)
	_, err = do(t, f, cfgFor(t, "complete", 0))
	rel = wantChange(t, f, err)
	if _, has := rel["userFraction"]; rel["status"] != "completed" || has {
		t.Fatalf("complete: status completed and no userFraction, got %v", rel)
	}
	if rel["inAppUpdatePriority"] != float64(2) {
		t.Fatalf("complete dropped fields: %v", rel)
	}
}

func TestHalt_Resume_Complete_Refusals(t *testing.T) {
	cases := []struct{ name, action, production, want string }{
		{"halt a completed release", "halt", prodNewDone, "Play Console"},
		{"halt with no rollout", "halt", prodOldOnly, "no rollout of versionCode 450005"},
		{"resume a completed release", "resume", prodNewDone, "already fully rolled out"},
		{"resume with no rollout", "resume", prodOldOnly, "no rollout of versionCode 450005"},
		{"resume when Play reports no fraction", "resume", `[{"versionCodes":["450005"],"status":"halted"}]`, "no rollout fraction"},
		{"complete a halted rollout", "complete", prodNewHalted, "use resume"},
		{"complete with no rollout", "complete", prodOldOnly, "no rollout of versionCode 450005"},
		{"complete a draft", "complete", `[{"versionCodes":["450005"],"status":"draft"}]`, "draft"},
	}
	for _, tc := range cases {
		f := newFake(t, internalHasNew, tc.production)
		_, err := do(t, f, cfgFor(t, tc.action, 0))
		t.Run(tc.name, func(t *testing.T) { wantRefused(t, f, err, tc.want) })
	}
}

// --- idempotent re-run -------------------------------------------------------------

func TestIdempotent_SameStateIsSuccessWithoutCommit(t *testing.T) {
	cases := []struct {
		action, production string
		fraction           float64
	}{
		{"start", prodNewAt5, 0.05},
		{"halt", prodNewHalted, 0},
		{"resume", prodNewAt20, 0},
		{"complete", prodNewDone, 0},
	}
	for _, tc := range cases {
		f := newFake(t, internalHasNew, tc.production)
		out, err := do(t, f, cfgFor(t, tc.action, tc.fraction))
		if err != nil {
			t.Fatalf("%s: a re-run of the same state must succeed: %v", tc.action, err)
		}
		wantNoWrite(t, f)
		if !strings.Contains(out, "nothing to do") {
			t.Fatalf("%s: summary = %q", tc.action, out)
		}
	}
}

// --- dry run -----------------------------------------------------------------------

func TestDryRun_ReadsValidatesAndChangesNothing(t *testing.T) {
	f := newFake(t, internalHasNew, prodOldOnly)
	cfg := cfgFor(t, "start", 0.05)
	cfg.DryRun = true
	out, err := do(t, f, cfg)
	if err != nil {
		t.Fatal(err)
	}
	wantNoWrite(t, f)
	if !strings.Contains(out, "dry run") || !strings.Contains(out, "would") {
		t.Fatalf("summary = %q", out)
	}
	// a dry run still refuses what a real run would refuse
	f = newFake(t, `[]`, prodOldOnly)
	_, err = do(t, f, cfg)
	wantRefused(t, f, err, "is not on the internal track")
}

// --- failures: the edit is deleted, nothing is committed -----------------------------

func TestAPIFailure_DeletesTheEditAndCommitsNothing(t *testing.T) {
	for _, failOn := range []string{"GET /edits/e1/tracks/internal", "GET /edits/e1/tracks/production", "PUT /edits/e1/tracks/production", "POST /edits/e1:commit"} {
		f := newFake(t, internalHasNew, prodOldOnly)
		f.failOn = failOn
		_, err := do(t, f, cfgFor(t, "start", 0.05))
		if err == nil {
			t.Fatalf("%s failing: the run succeeded", failOn)
		}
		if f.committed {
			t.Fatalf("%s failing: committed anyway", failOn)
		}
		if f.count("DELETE /edits/e1") != 1 {
			t.Fatalf("%s failing: the edit was not deleted: %v", failOn, f.calls)
		}
		if !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), "\n") {
			t.Fatalf("%s failing: error = %q", failOn, err.Error())
		}
	}
	// the edit cannot even be opened: nothing to delete, still a failure
	f := newFake(t, internalHasNew, prodOldOnly)
	f.failOn = "POST /edits"
	if _, err := do(t, f, cfgFor(t, "start", 0.05)); err == nil || f.count("DELETE ") != 0 {
		t.Fatalf("err = %v, calls %v", err, f.calls)
	}
}

// A write is never repeated (a second commit or update could act twice); only reads retry.
func TestWritesAreNeverRetried_ReadsAre(t *testing.T) {
	f := newFake(t, internalHasNew, prodOldOnly)
	f.failOn = "PUT /edits/e1/tracks/production"
	_, _ = do(t, f, cfgFor(t, "start", 0.05))
	if n := f.count("PUT "); n != 1 {
		t.Fatalf("the track update was sent %d times", n)
	}
	f = newFake(t, internalHasNew, prodOldOnly)
	f.failOn = "POST /edits/e1:commit"
	_, _ = do(t, f, cfgFor(t, "start", 0.05))
	if n := f.count("POST /edits/e1:commit"); n != 1 {
		t.Fatalf("the commit was sent %d times", n)
	}
	// A network error (no answer at all) is not retried for a write either: the
	// server may have applied it.
	for _, w := range []string{"PUT /edits/e1/tracks/production", "POST /edits/e1:commit"} {
		f = newFake(t, internalHasNew, prodOldOnly)
		f.dropOn = w
		if _, err := do(t, f, cfgFor(t, "start", 0.05)); err == nil {
			t.Fatalf("%s: a dropped connection was reported as success", w)
		}
		if n := f.count(w); n != 1 {
			t.Fatalf("%s was sent %d times after a network error", w, n)
		}
	}
	f = newFake(t, internalHasNew, prodOldOnly)
	f.failOn = "GET /edits/e1/tracks/production"
	_, _ = do(t, f, cfgFor(t, "start", 0.05))
	if n := f.count("GET /edits/e1/tracks/production"); n < 2 {
		t.Fatalf("a failing read was tried %d time(s), want a retry", n)
	}
}

// Play answering for another track than the one asked is a failure, not data.
func TestTrackAnswerMustNameTheTrackAsked(t *testing.T) {
	f := newFake(t, internalHasNew, prodOldOnly)
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tracks/production") && r.Method == http.MethodGet {
			f.calls = append(f.calls, "GET /edits/e1/tracks/production")
			_, _ = w.Write([]byte(`{"track":"beta","releases":` + prodOldOnly + `}`))
			return
		}
		f.serve(w, r)
	})
	_, err := do(t, f, cfgFor(t, "start", 0.05))
	wantRefused(t, f, err, "answered for track")
}

// --- the token never leaves the API host ---------------------------------------------

func TestRedirectsAreNotFollowed(t *testing.T) {
	other := 0
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other++
		_, _ = w.Write([]byte(`{"id":"e1"}`))
	}))
	defer evil.Close()
	f := newFake(t, internalHasNew, prodOldOnly)
	f.redirectTo = evil.URL
	_, err := do(t, f, cfgFor(t, "start", 0.05))
	if err == nil {
		t.Fatal("a redirect answer was accepted")
	}
	if other != 0 {
		t.Fatalf("the token was sent to another host (%d request(s))", other)
	}
}

func TestTokenNeverPrinted_EvenWhenTheAPIEchoesIt(t *testing.T) {
	f := newFake(t, internalHasNew, prodOldOnly)
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// a hostile / broken backend that reflects the Authorization header in its error
		http.Error(w, `{"error":{"message":"bad `+r.Header.Get("Authorization")+`"}}`, http.StatusForbidden)
	})
	var stdout, stderr bytes.Buffer
	code := realMain([]string{"-package", testPkg, "-version-code", "450005", "-version-name", "0.45.0", "-action", "start", "-fraction", "0.05", "-dry-run=false"},
		func(string) string { return testToken }, func(tok string) *client { c := newClient(f.srv.URL, tok); c.sleep = func(time.Duration) {}; return c },
		openedFile(t, "ut-docs#6411"), &stdout, &stderr)
	if code == 0 {
		t.Fatal("a 403 was accepted")
	}
	if strings.Contains(stdout.String()+stderr.String(), testToken) {
		t.Fatalf("the token was printed: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "HTTP 403") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// --- summary ---------------------------------------------------------------------------

func TestSummaryIsPlainAndComplete(t *testing.T) {
	f := newFake(t, internalHasNew, prodNewAt5)
	out, err := do(t, f, cfgFor(t, "increase", 0.2))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"increase", "0.45.0", "450005", "5%", "20%", "ut-docs#6411", "committed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q:\n%s", want, out)
		}
	}
}
