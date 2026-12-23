package pluginsnapshotupload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0270 section 5, contract B2 (ut-docs#8637): a snapshot the cloud holds
// is deleted there once its upload is switched off on this till. Neutral: no
// plugin, feature or vendor is named here.

type fakeDeleteStore struct {
	sent      []data.CloudSnapshotRef
	pending   []data.CloudSnapshotRef
	withdrawn []string
	done      []string
}

func (f *fakeDeleteStore) SentSnapshots(context.Context) ([]data.CloudSnapshotRef, error) {
	return f.sent, nil
}
func (f *fakeDeleteStore) Withdraw(_ context.Context, p, n string, _ time.Time) error {
	f.withdrawn = append(f.withdrawn, key(p, n))
	var keep []data.CloudSnapshotRef
	for _, r := range f.sent {
		if r.PluginID != p || r.Name != n {
			keep = append(keep, r)
		}
	}
	f.sent = keep
	f.pending = append(f.pending, data.CloudSnapshotRef{PluginID: p, Name: n})
	return nil
}
func (f *fakeDeleteStore) PendingDeletes(context.Context, int) ([]data.CloudSnapshotRef, error) {
	return f.pending, nil
}
func (f *fakeDeleteStore) DoneDelete(_ context.Context, p, n string) error {
	f.done = append(f.done, key(p, n))
	var keep []data.CloudSnapshotRef
	for _, r := range f.pending {
		if r.PluginID != p || r.Name != n {
			keep = append(keep, r)
		}
	}
	f.pending = keep
	return nil
}

func ref(p, n string) data.CloudSnapshotRef { return data.CloudSnapshotRef{PluginID: p, Name: n} }

func offFor(ids ...string) DeleteOptions {
	return DeleteOptions{SwitchedOff: func(_ context.Context, p, n string) bool {
		for _, id := range ids {
			if id == key(p, n) {
				return true
			}
		}
		return false
	}}
}

func TestRunDeletes_SwitchedOffSentSnapshotIsDeletedOnce(t *testing.T) {
	st := &fakeDeleteStore{sent: []data.CloudSnapshotRef{ref("p", "a"), ref("p", "b")}}
	var calls []string
	del := func(_ context.Context, r data.CloudSnapshotRef) error {
		calls = append(calls, key(r.PluginID, r.Name))
		return nil
	}
	res := RunDeletes(context.Background(), st, del, offFor("p/a"))
	if res.Failed || res.Deleted != 1 || len(calls) != 1 || calls[0] != "p/a" {
		t.Fatalf("res %+v calls %v, want one delete of p/a", res, calls)
	}
	if len(st.withdrawn) != 1 || len(st.done) != 1 || len(st.pending) != 0 {
		t.Fatalf("store %+v", st)
	}
	// Later runs: nothing more to delete.
	res = RunDeletes(context.Background(), st, del, offFor("p/a"))
	if len(calls) != 1 || res.Deleted != 0 {
		t.Fatalf("a second run deleted again: %v", calls)
	}
}

func TestRunDeletes_NoSwitchCheckDeletesNothing(t *testing.T) {
	st := &fakeDeleteStore{sent: []data.CloudSnapshotRef{ref("p", "a")}}
	res := RunDeletes(context.Background(), st, func(context.Context, data.CloudSnapshotRef) error {
		t.Fatal("deleted without a switch check")
		return nil
	}, DeleteOptions{})
	if res.Failed || len(st.withdrawn) != 0 {
		t.Fatalf("res %+v store %+v", res, st)
	}
}

func TestRunDeletes_Answers(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		done      bool
		failed    bool
		retryWait time.Duration
	}{
		{"deleted", nil, true, false, 0},
		{"final refusal (400, 403 main till, 404, 405)", &RefusedError{Status: 403, Code: "main_till_required"}, true, false, 0},
		{"server error", &StatusError{Status: 503}, false, true, 0},
		{"network error", errors.New("dial tcp: refused"), false, true, 0},
		{"rate limited", &RateLimitedError{RetryAfter: 5 * time.Second}, false, true, rateLimitFloor},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := &fakeDeleteStore{pending: []data.CloudSnapshotRef{ref("p", "a"), ref("p", "b")}}
			calls := 0
			res := RunDeletes(context.Background(), st, func(context.Context, data.CloudSnapshotRef) error {
				calls++
				return c.err
			}, DeleteOptions{})
			if got := len(st.done) > 0; got != c.done {
				t.Fatalf("done %v, want %v", st.done, c.done)
			}
			if res.Failed != c.failed || res.RetryAfter != c.retryWait {
				t.Fatalf("res %+v", res)
			}
			if c.failed && (calls != 1 || len(st.pending) != 2) {
				t.Fatalf("a transient answer must stop the run and keep it pending: calls %d pending %v", calls, st.pending)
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
