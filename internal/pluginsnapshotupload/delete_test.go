package pluginsnapshotupload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0270 section 5, contract B2 (ut-docs#8637): a snapshot the cloud holds
// is deleted there once its upload is switched off on this till. Neutral: no
// plugin, feature or vendor is named here.

// fakeDeleteStore keeps the switch state like data.CloudSnapshotRepo:
// "armed" or "pending" per snapshot, plus queued puts.
type fakeDeleteStore struct {
	state   map[string]string
	queued  map[string]bool
	retryAt map[string]time.Time
	tries   map[string]int
	done    []string
}

func newStore() *fakeDeleteStore {
	return &fakeDeleteStore{state: map[string]string{}, queued: map[string]bool{}, retryAt: map[string]time.Time{}, tries: map[string]int{}}
}

func split(k string) (string, string) {
	p, n, _ := strings.Cut(k, "/")
	return p, n
}

func (f *fakeDeleteStore) TrackedSnapshots(context.Context) ([]data.CloudSnapshotRef, error) {
	var out []data.CloudSnapshotRef
	for k := range f.state {
		p, n := split(k)
		out = append(out, ref(p, n))
	}
	return out, nil
}
func (f *fakeDeleteStore) ObserveSwitch(_ context.Context, p, n string, sw data.CloudSnapshotSwitch, _ time.Time) (bool, error) {
	k := key(p, n)
	switch sw {
	case data.SnapshotSwitchOn:
		if f.state[k] == "" || f.state[k] == "idle" {
			f.state[k] = "armed"
		}
		return false, nil
	case data.SnapshotSwitchUnknown:
		return false, nil
	}
	created := f.state[k] == "armed" || (f.state[k] == "" && sw == data.SnapshotSwitchOffGrantHeld)
	if created {
		f.state[k] = "pending"
	}
	if f.state[k] == "pending" {
		delete(f.queued, k)
	}
	return created, nil
}
func (f *fakeDeleteStore) PendingDeletes(_ context.Context, now time.Time, _ int) ([]data.CloudSnapshotPendingDelete, error) {
	var out []data.CloudSnapshotPendingDelete
	for k, st := range f.state {
		if st != "pending" || now.Before(f.retryAt[k]) {
			continue
		}
		p, n := split(k)
		out = append(out, data.CloudSnapshotPendingDelete{PluginID: p, Name: n, Tries: f.tries[k], Queued: f.queued[k]})
	}
	sort.Slice(out, func(i, j int) bool { return key(out[i].PluginID, out[i].Name) < key(out[j].PluginID, out[j].Name) })
	return out, nil
}
func (f *fakeDeleteStore) DoneDelete(_ context.Context, p, n string) error {
	f.done = append(f.done, key(p, n))
	f.state[key(p, n)] = "idle"
	return nil
}
func (f *fakeDeleteStore) DeleteFailed(_ context.Context, p, n string, retryAt time.Time) error {
	f.retryAt[key(p, n)] = retryAt
	f.tries[key(p, n)]++
	return nil
}

func ref(p, n string) data.CloudSnapshotRef { return data.CloudSnapshotRef{PluginID: p, Name: n} }

// switches answers the switch state per "plugin/name": "on", "off",
// "held" (off, grant held), or unknown when missing.
func switches(m map[string]string, now time.Time, declared ...data.CloudSnapshotRef) DeleteOptions {
	return DeleteOptions{
		Now:      func() time.Time { return now },
		Declared: func(context.Context) []data.CloudSnapshotRef { return declared },
		SwitchState: func(_ context.Context, p, n string) data.CloudSnapshotSwitch {
			return map[string]data.CloudSnapshotSwitch{"on": data.SnapshotSwitchOn, "off": data.SnapshotSwitchOff, "held": data.SnapshotSwitchOffGrantHeld}[m[key(p, n)]]
		},
	}
}

// First sight off with the grant held owes one delete, once.
func TestRunDeletes_FirstSightOffWithGrantHeld(t *testing.T) {
	st, now := newStore(), time.Now()
	var calls []string
	decl := []data.CloudSnapshotRef{ref("p", "held"), ref("p", "off")}
	sw := map[string]string{"p/held": "held", "p/off": "off"}
	for range 3 {
		RunDeletes(context.Background(), st, recorder(&calls, nil), switches(sw, now, decl...))
	}
	if len(calls) != 1 || calls[0] != "p/held" {
		t.Fatalf("calls %v, want one delete of p/held", calls)
	}
}

func recorder(calls *[]string, err func(data.CloudSnapshotRef) error) Deleter {
	return func(_ context.Context, r data.CloudSnapshotRef) error {
		*calls = append(*calls, key(r.PluginID, r.Name))
		if err == nil {
			return nil
		}
		return err(r)
	}
}

// G2: a declared snapshot seen on and then switched off is deleted once,
// whether or not this till ever uploaded it.
func TestRunDeletes_DeclaredSnapshotSwitchedOffIsDeletedOnce(t *testing.T) {
	st, now := newStore(), time.Now()
	var calls []string
	del := recorder(&calls, nil)
	decl := []data.CloudSnapshotRef{ref("p", "a"), ref("p", "b")}
	sw := map[string]string{"p/a": "on", "p/b": "on"}
	if res := RunDeletes(context.Background(), st, del, switches(sw, now, decl...)); res.Failed || len(calls) != 0 {
		t.Fatalf("res %+v calls %v while on", res, calls)
	}
	sw["p/a"] = "off"
	res := RunDeletes(context.Background(), st, del, switches(sw, now, decl...))
	if res.Failed || res.Deleted != 1 || len(calls) != 1 || calls[0] != "p/a" {
		t.Fatalf("res %+v calls %v, want one delete of p/a", res, calls)
	}
	for range 3 {
		RunDeletes(context.Background(), st, del, switches(sw, now, decl...))
	}
	if len(calls) != 1 {
		t.Fatalf("deleted again on later runs: %v", calls)
	}
}

// Never seen on (a plugin that never held cloud:records lists no names; a
// satellite and an unreadable state are unknown): nothing is deleted.
func TestRunDeletes_NeverOnOrUnknownDeletesNothing(t *testing.T) {
	st, now := newStore(), time.Now()
	var calls []string
	decl := []data.CloudSnapshotRef{ref("p", "a"), ref("p", "b")}
	RunDeletes(context.Background(), st, recorder(&calls, nil), switches(map[string]string{"p/a": "off"}, now, decl...))
	RunDeletes(context.Background(), st, recorder(&calls, nil), DeleteOptions{Now: func() time.Time { return now }})
	if len(calls) != 0 {
		t.Fatalf("calls %v", calls)
	}
}

// G1: a pending delete with a queued put: while the upload is on the put
// goes first (its acceptance clears the delete); once off, the delete is
// sent and the put dropped.
func TestRunDeletes_QueuedPutGoesFirstWhileOn(t *testing.T) {
	st, now := newStore(), time.Now()
	st.state["p/a"], st.queued["p/a"] = "pending", true // fixture
	var calls []string
	decl := []data.CloudSnapshotRef{ref("p", "a")}
	RunDeletes(context.Background(), st, recorder(&calls, nil), switches(map[string]string{"p/a": "on"}, now, decl...))
	if len(calls) != 0 || st.state["p/a"] != "pending" {
		t.Fatalf("calls %v state %v: the queued put goes first", calls, st.state)
	}
	RunDeletes(context.Background(), st, recorder(&calls, nil), switches(map[string]string{"p/a": "off"}, now, decl...))
	if len(calls) != 1 || st.queued["p/a"] {
		t.Fatalf("calls %v queued %v: off sends the delete and drops the put", calls, st.queued)
	}
}

// G3: a delete that stays pending waits for its own retry; the others in
// the run go on. Only a 429 stops the run.
func TestRunDeletes_Answers(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		done      bool
		kept      bool
		retryWait time.Duration
	}{
		{"deleted", nil, true, false, 0},
		{"final refusal (400, 403 main till, 404, 405)", &RefusedError{Status: 403, Code: "main_till_required"}, true, false, 0},
		{"server error", &StatusError{Status: 503}, false, true, 0},
		{"unknown 403", &StatusError{Status: 403, Code: "something_new"}, false, true, 0},
		{"network error", errors.New("dial tcp: refused"), false, true, 0},
		{"rate limited", &RateLimitedError{RetryAfter: 5 * time.Second}, false, false, rateLimitFloor},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, now := newStore(), time.Now()
			st.state["p/a"], st.state["p/b"] = "pending", "pending"
			var calls []string
			res := RunDeletes(context.Background(), st, recorder(&calls, func(r data.CloudSnapshotRef) error {
				if r.Name == "a" {
					return c.err
				}
				return nil
			}), DeleteOptions{Now: func() time.Time { return now }})
			if got := slices.Contains(st.done, "p/a"); got != c.done {
				t.Fatalf("done %v, want p/a done %v", st.done, c.done)
			}
			if res.RetryAfter != c.retryWait {
				t.Fatalf("res %+v", res)
			}
			if c.retryWait > 0 {
				if !res.Failed || len(calls) != 1 {
					t.Fatalf("a 429 stops the run: res %+v calls %v", res, calls)
				}
				return
			}
			if !slices.Contains(st.done, "p/b") {
				t.Fatalf("calls %v done %v: the other delete must go on", calls, st.done)
			}
			if c.kept {
				if res.Failed || res.Kept != 1 || !st.retryAt["p/a"].After(now) {
					t.Fatalf("res %+v retry %v: kept pending with its own retry, run not failed", res, st.retryAt)
				}
				calls = nil
				RunDeletes(context.Background(), st, recorder(&calls, nil), DeleteOptions{Now: func() time.Time { return now }})
				if len(calls) != 0 {
					t.Fatalf("retried before its time: %v", calls)
				}
			}
		})
	}
}

func TestHTTPDeleter_Request(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT string
	var gotLen int64
	var q map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth, gotCT, gotLen = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.ContentLength
		q = r.URL.Query()
		io.WriteString(w, `{"data":{"deleted":true}}`)
	}))
	defer srv.Close()
	del := NewHTTPDeleter(srv.Client(), srv.URL+"/api/", "store-1", "tok")
	if err := del(context.Background(), ref("p.one", "a b")); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/api/v1/stores/plugin-records/snapshot" || gotAuth != "Bearer tok" || gotCT != "" || gotLen > 0 {
		t.Fatalf("%s %s auth=%q ct=%q len=%d", gotMethod, gotPath, gotAuth, gotCT, gotLen)
	}
	if len(q) != 3 || q["store_id"][0] != "store-1" || q["plugin_id"][0] != "p.one" || q["name"][0] != "a b" {
		t.Fatalf("query %v, want exactly store_id, plugin_id and name", q)
	}
}

// Contract B2's answer table: what is done, what is retried.
func TestHTTPDeleter_Answers(t *testing.T) {
	final := func(t *testing.T, err error) {
		var re *RefusedError
		if !errors.As(err, &re) {
			t.Fatalf("want a final answer, got %v", err)
		}
	}
	retry := func(t *testing.T, err error) {
		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("want a retried status, got %v", err)
		}
	}
	cases := []struct {
		status int
		body   string
		check  func(t *testing.T, err error)
	}{
		{200, `{"data":{"deleted":true}}`, func(t *testing.T, err error) {
			if err != nil {
				t.Fatal(err)
			}
		}},
		{400, `{"error":{"code":"invalid_request"}}`, final},
		{403, `{"error":{"code":"main_till_required"}}`, final},
		{403, `{"error":{"code":"device_credential_required"}}`, final},
		{403, `{"error":{"code":"consumer_unknown"}}`, final},
		{404, `{"error":{"code":"not_found"}}`, final},
		{405, `{"error":{"code":"method_not_allowed"}}`, final},
		{429, `{"error":{"code":"rate_limited"}}`, func(t *testing.T, err error) {
			var rl *RateLimitedError
			if !errors.As(err, &rl) || rl.RetryAfter != 90*time.Second {
				t.Fatalf("%v", err)
			}
		}},
		{401, `{"error":{"code":"device_revoked"}}`, retry},
		{503, ``, retry},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		err := NewHTTPDeleter(srv.Client(), srv.URL, "s", "tok-canary")(context.Background(), ref("p", "n"))
		srv.Close()
		c.check(t, err)
		if err != nil && strings.Contains(err.Error(), "canary") {
			t.Fatalf("%d: the error carries the token: %v", c.status, err)
		}
	}
}
