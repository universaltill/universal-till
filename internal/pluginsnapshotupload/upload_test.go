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

// ut-docs#8637 (ADR-0270 section 4): the upload step of the plugin cloud
// snapshot queue. No plugin, feature or vendor is named here.

type fakeStore struct {
	rows    []data.CloudSnapshotQueued
	sent    []string
	refused map[string]refusal
}

type refusal struct {
	code    string
	retryAt time.Time
}

func key(p, n string) string { return p + "/" + n }

func (f *fakeStore) Sendable(context.Context, time.Time, int) ([]data.CloudSnapshotQueued, error) {
	return f.rows, nil
}
func (f *fakeStore) MarkSent(_ context.Context, p, n string, rev int64, _ time.Time) error {
	f.sent = append(f.sent, key(p, n))
	return nil
}
func (f *fakeStore) MarkRefused(_ context.Context, p, n string, rev int64, code string, _, retryAt time.Time) error {
	if f.refused == nil {
		f.refused = map[string]refusal{}
	}
	f.refused[key(p, n)] = refusal{code, retryAt}
	return nil
}

var t0 = time.Now().UTC().Truncate(time.Second)

func opts() Options {
	return Options{
		Now:     func() time.Time { return t0 },
		Version: func(context.Context, string) string { return "1.2.3" },
		Allowed: func(context.Context, string, string) bool { return true },
	}
}

func two() *fakeStore {
	return &fakeStore{rows: []data.CloudSnapshotQueued{
		{PluginID: "p.one", Name: "a", Rev: 3, Payload: []byte(`{"x":1}`)},
		{PluginID: "p.one", Name: "b", Rev: 1, Payload: []byte(`{"x":2}`)},
	}}
}

func TestRun_AcceptedMarksSent(t *testing.T) {
	st := two()
	var got []Request
	res := Run(context.Background(), st, func(_ context.Context, r Request) error { got = append(got, r); return nil }, opts())
	if res.Sent != 2 || res.Failed || len(st.sent) != 2 {
		t.Fatalf("res %+v sent %v", res, st.sent)
	}
	if got[0].PluginID != "p.one" || got[0].Name != "a" || got[0].Rev != 3 || got[0].PluginVersion != "1.2.3" || string(got[0].Body) != `{"x":1}` {
		t.Fatalf("request %+v", got[0])
	}
}

func TestRun_RefusedForContentIsNotResent(t *testing.T) {
	for _, status := range []int{400, 413} {
		st := two()
		res := Run(context.Background(), st, func(_ context.Context, r Request) error {
			if r.Name == "a" {
				return &RefusedError{Status: status, Code: "invalid_request"}
			}
			return nil
		}, opts())
		ref := st.refused["p.one/a"]
		if ref.code != "invalid_request" || !ref.retryAt.IsZero() {
			t.Fatalf("%d: refusal %+v, want the code and no retry time", status, ref)
		}
		if res.Sent != 1 || res.Refused != 1 || len(st.sent) != 1 || st.sent[0] != "p.one/b" {
			t.Fatalf("%d: one refused row must not stop the next: res %+v sent %v", status, res, st.sent)
		}
		if !res.Failed {
			t.Fatalf("%d: a refusal is reported as failing", status)
		}
	}
}

func TestRun_RefusedForShopStateRetriesInAnHour(t *testing.T) {
	for _, status := range []int{403, 404} {
		st := two()
		Run(context.Background(), st, func(context.Context, Request) error {
			return &RefusedError{Status: status, Code: "feature_off"}
		}, opts())
		ref := st.refused["p.one/a"]
		if ref.code != "feature_off" || !ref.retryAt.Equal(t0.Add(time.Hour)) {
			t.Fatalf("%d: refusal %+v, want a retry in one hour", status, ref)
		}
	}
}

func TestRun_RateLimitedStopsAndKeepsQueued(t *testing.T) {
	cases := []struct{ after, want time.Duration }{
		{90 * time.Second, 90 * time.Second},
		{0, time.Minute},           // no header: a floor
		{5 * time.Hour, time.Hour}, // capped
	}
	for _, c := range cases {
		st := two()
		calls := 0
		res := Run(context.Background(), st, func(context.Context, Request) error {
			calls++
			return &RateLimitedError{RetryAfter: c.after}
		}, opts())
		if calls != 1 || len(st.sent) != 0 || len(st.refused) != 0 {
			t.Fatalf("calls %d sent %v refused %v: a 429 stops the run and marks nothing", calls, st.sent, st.refused)
		}
		if res.RetryAfter != c.want || !res.Failed {
			t.Fatalf("res %+v, want retry after %s", res, c.want)
		}
	}
}

func TestRun_TransportErrorStopsAndKeepsQueued(t *testing.T) {
	st := two()
	calls := 0
	res := Run(context.Background(), st, func(context.Context, Request) error { calls++; return errors.New("dial") }, opts())
	if calls != 1 || len(st.sent) != 0 || len(st.refused) != 0 || !res.Failed || res.Err == nil {
		t.Fatalf("calls %d res %+v", calls, res)
	}
}

func TestRun_OtherStatusKeepsQueuedAndReportsIt(t *testing.T) {
	st := two()
	res := Run(context.Background(), st, func(context.Context, Request) error {
		return &StatusError{Status: 401, Code: "device_revoked"}
	}, opts())
	if len(st.refused) != 0 || len(st.sent) != 0 || !res.Failed || res.StopStatus != 401 || res.StopCode != "device_revoked" {
		t.Fatalf("res %+v refused %v", res, st.refused)
	}
}

func TestRun_GateClosedSendsNothing(t *testing.T) {
	st := two()
	o := opts()
	o.Allowed = func(_ context.Context, _ string, name string) bool { return name != "a" }
	calls := 0
	res := Run(context.Background(), st, func(context.Context, Request) error { calls++; return nil }, o)
	ref := st.refused["p.one/a"]
	if calls != 1 || ref.code != data.CloudSnapshotGateClosed || !ref.retryAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("calls %d refusal %+v", calls, ref)
	}
	if res.Failed {
		t.Fatal("a closed gate is the shop's choice, not a failure")
	}
}

func TestHTTPPutter_Request(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT, gotBody string
	var q map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth, gotCT = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		q = r.URL.Query()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		io.WriteString(w, `{"data":{"stored":true,"stale":false}}`)
	}))
	defer srv.Close()
	put := NewHTTPPutter(srv.Client(), srv.URL+"/api/", "store-1", "tok")
	err := put(context.Background(), Request{PluginID: "p.one", Name: "a b", Rev: 7, PluginVersion: "1.2.3", Body: []byte(`{"x":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/stores/plugin-records/snapshot" || gotAuth != "Bearer tok" || gotCT != "application/json" || gotBody != `{"x":1}` {
		t.Fatalf("%s %s auth=%q ct=%q body=%q", gotMethod, gotPath, gotAuth, gotCT, gotBody)
	}
	for k, want := range map[string]string{"store_id": "store-1", "plugin_id": "p.one", "name": "a b", "rev": "7", "plugin_version": "1.2.3"} {
		if len(q[k]) != 1 || q[k][0] != want {
			t.Errorf("query %s = %v, want %q", k, q[k], want)
		}
	}
}

func TestHTTPPutter_Answers(t *testing.T) {
	const secretBody = `{"x":"canary-snapshot"}`
	cases := []struct {
		status int
		header string
		body   string
		check  func(t *testing.T, err error)
	}{
		{200, "", `{"data":{"stored":true,"stale":true}}`, func(t *testing.T, err error) {
			if err != nil {
				t.Fatalf("stale is accepted: %v", err)
			}
		}},
		{400, "", `{"error":{"code":"invalid_projection","message":"m"}}`, func(t *testing.T, err error) {
			var re *RefusedError
			if !errors.As(err, &re) || re.Status != 400 || re.Code != "invalid_projection" {
				t.Fatalf("%v", err)
			}
		}},
		{403, "", `{"error":{"code":"plan_not_entitled"}}`, func(t *testing.T, err error) {
			var re *RefusedError
			if !errors.As(err, &re) || re.Code != "plan_not_entitled" {
				t.Fatalf("%v", err)
			}
		}},
		{404, "", `not json`, func(t *testing.T, err error) {
			var re *RefusedError
			if !errors.As(err, &re) || re.Code != "http_404" {
				t.Fatalf("%v", err)
			}
		}},
		{413, "", `{"error":{"code":"payload_too_large"}}`, func(t *testing.T, err error) {
			var re *RefusedError
			if !errors.As(err, &re) || re.Status != 413 {
				t.Fatalf("%v", err)
			}
		}},
		{400, "", `{"error":{"code":"<script>alert(1)</script>"}}`, func(t *testing.T, err error) {
			var re *RefusedError
			if !errors.As(err, &re) || re.Code != "http_400" {
				t.Fatalf("a hostile code must not be kept: %v", err)
			}
		}},
		{429, "120", `{"error":{"code":"rate_limited"}}`, func(t *testing.T, err error) {
			var rl *RateLimitedError
			if !errors.As(err, &rl) || rl.RetryAfter != 120*time.Second {
				t.Fatalf("%v", err)
			}
		}},
		{503, "", ``, func(t *testing.T, err error) {
			var se *StatusError
			if !errors.As(err, &se) || se.Status != 503 {
				t.Fatalf("%v", err)
			}
		}},
		{401, "", `{"error":{"code":"device_revoked"}}`, func(t *testing.T, err error) {
			var se *StatusError
			if !errors.As(err, &se) || se.Status != 401 || se.Code != "device_revoked" {
				t.Fatalf("%v", err)
			}
		}},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.header != "" {
				w.Header().Set("Retry-After", c.header)
			}
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		err := NewHTTPPutter(srv.Client(), srv.URL, "s", "tok-canary")(context.Background(), Request{PluginID: "p", Name: "n", Rev: 1, Body: []byte(secretBody)})
		srv.Close()
		c.check(t, err)
		if err != nil && (strings.Contains(err.Error(), "canary") || strings.Contains(err.Error(), "message")) {
			t.Fatalf("%d: the error carries a secret, the snapshot or the cloud's text: %v", c.status, err)
		}
	}
}

func TestHTTPPutter_TransportErrorHidesURLAndToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	err := NewHTTPPutter(http.DefaultClient, url, "store-canary", "tok-canary")(context.Background(), Request{PluginID: "p", Name: "n", Rev: 1, Body: []byte(`{}`)})
	if err == nil || strings.Contains(err.Error(), "canary") {
		t.Fatalf("err = %v", err)
	}
}
