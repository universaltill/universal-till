package pages

import (
	"net/http"
	"strings"
	"testing"
)

// ut-docs#8088 (F6 of the #7183 review): a pull tick against an unreachable
// main must wait out one timeout, not two. When the cloud-links GET (the
// tick's first request) fails at the transport level, the tick reports the
// main as unreachable and ends there, without starting the admin GET.
func TestSyncPullTick_LinksTransportErrorSkipsAdminGet_8088(t *testing.T) {
	logs := captureLogs(t)
	m := newLinksMain(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/sync/cloud-links" {
			return false
		}
		// Drop the connection with no answer: the client sees a transport
		// error, the same as a main that went away mid-request.
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("test server cannot hijack")
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		return true
	})
	seedMainLinks(t, m.pullTestPrimary)
	replica := tickAgainst(t, m)

	if m.index("/api/sync/cloud-links") < 0 {
		t.Fatalf("links were never requested: %v", m.visited)
	}
	if i := m.index("/api/sync/admin"); i >= 0 {
		t.Fatalf("admin GET started after the links GET hit a transport error (a second timeout): %v", m.visited)
	}
	if !strings.Contains(logs.String(), "primary unreachable") {
		t.Errorf("unreachable main not reported; log:\n%s", logs.String())
	}
	for _, k := range []string{"sync.pull_version", "sync.last_contact_at", "sync.last_pull_ok_at"} {
		if v, _, _ := replica.Settings.Get(t.Context(), k); v != "" {
			t.Errorf("%s = %q written on an unreachable main", k, v)
		}
	}
}

// An HTTP answer on the links GET (any status) proves the main is reachable:
// the admin GET still runs in the same tick. Pins that the skip is for
// transport errors only.
func TestSyncPullTick_LinksHTTPErrorStillPullsAdmin_8088(t *testing.T) {
	m := newLinksMain(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/sync/cloud-links" {
			http.Error(w, "x", http.StatusInternalServerError)
			return true
		}
		return false
	})
	seedMainLinks(t, m.pullTestPrimary)
	replica := tickAgainst(t, m)
	if m.index("/api/sync/admin") < 0 {
		t.Fatalf("admin GET skipped after an HTTP answer on the links GET: %v", m.visited)
	}
	if v, _, _ := replica.Settings.Get(t.Context(), "sync.pull_version"); v == "" {
		t.Error("admin bundle not applied")
	}
}
