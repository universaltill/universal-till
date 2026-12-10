package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7183 (ADR-0162 §4 amendment 2026-12-10): GET /api/sync/cloud-links
// and the replica tick's fetch-before / apply-after ordering.

func seedMainLinks(t *testing.T, p *pullTestPrimary) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at, base) VALUES ('item', 'cloud-i1', 'local-i1', 3, 'x', '{"price":100}')`,
		`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('category', 'cloud-c1', 'local-c1', 0, 'x')`,
	} {
		if _, err := p.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func linksGet(t *testing.T, base, bearer, query string) (int, map[string]json.RawMessage) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/sync/cloud-links"+query, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env map[string]json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env
}

// T11
func TestSyncCloudLinksEndpoint_7183(t *testing.T) {
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)

	if code, _ := linksGet(t, p.server.URL, "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no bearer: %d, want 401", code)
	}

	code, env := linksGet(t, p.server.URL, "token-abc", "")
	if code != http.StatusOK {
		t.Fatalf("enrolled till: %d", code)
	}
	if string(env["error"]) != "null" {
		t.Fatalf("error = %s, want null", env["error"])
	}
	var full cloudLinksBundleResponse
	if err := json.Unmarshal(env["data"], &full); err != nil {
		t.Fatal(err)
	}
	if full.Version == "" || full.Unchanged || len(full.Bundle.Links) != 2 {
		t.Fatalf("full answer = %+v", full)
	}

	_, env = linksGet(t, p.server.URL, "token-abc", "?have="+full.Version)
	var same cloudLinksBundleResponse
	if err := json.Unmarshal(env["data"], &same); err != nil {
		t.Fatal(err)
	}
	if !same.Unchanged || len(same.Bundle.Links) != 0 || same.Version != full.Version {
		t.Fatalf("?have= answer = %+v, want unchanged and empty", same)
	}

	// A till that is itself a replica refuses to serve (409).
	if err := p.dp.Settings.Set(t.Context(), "sync.primary_url", "http://other-main"); err != nil {
		t.Fatal(err)
	}
	if code, _ := linksGet(t, p.server.URL, "token-abc", ""); code != http.StatusConflict {
		t.Fatalf("serving replica: %d, want 409", code)
	}
}

// linksMain wraps a real primary with the ability to break chosen paths and
// records the request order (the primary's own visited list is path-only and
// not safe to share with a custom server).
type linksMain struct {
	*pullTestPrimary
	srv     *httptest.Server
	visited []string
}

func newLinksMain(t *testing.T, override func(w http.ResponseWriter, r *http.Request) bool) *linksMain {
	t.Helper()
	p := newPullTestPrimary(t)
	m := &linksMain{pullTestPrimary: p}
	mux := http.NewServeMux()
	registerSyncAdmin(mux, p.dp)
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.visited = append(m.visited, r.URL.Path)
		if override != nil && override(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *linksMain) index(path string) int {
	for i, v := range m.visited {
		if v == path {
			return i
		}
	}
	return -1
}

func replicaLinkIDs(t *testing.T, d *common.Deps) string {
	t.Helper()
	rows, err := d.Db.Query(`SELECT entity || '/' || cloud_id || '=' || local_id FROM cloud_links ORDER BY entity, cloud_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func tickAgainst(t *testing.T, m *linksMain) *common.Deps {
	t.Helper()
	replica := newPullTestReplica(t, m.srv.URL)
	syncPullTick(t.Context(), replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
	return replica
}

// T12
func TestSyncPullTick_CloudLinksFetchedBeforeAdminAppliedAfter_7183(t *testing.T) {
	t.Run("order and mirror", func(t *testing.T) {
		m := newLinksMain(t, nil)
		seedMainLinks(t, m.pullTestPrimary)
		replica := tickAgainst(t, m)
		li, ai := m.index("/api/sync/cloud-links"), m.index("/api/sync/admin")
		if li < 0 || ai < 0 || li > ai {
			t.Fatalf("request order = %v, want cloud-links before admin", m.visited)
		}
		if got := replicaLinkIDs(t, replica); got != "category/cloud-c1=local-c1,item/cloud-i1=local-i1" {
			t.Fatalf("replica links = %q", got)
		}
		if v, _, _ := replica.Settings.Get(t.Context(), data.SyncCloudLinksVersionKey); v == "" {
			t.Error("version setting not recorded")
		}
	})
	t.Run("admin rejected, links not applied", func(t *testing.T) {
		m := newLinksMain(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/sync/admin" {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			}
			return false
		})
		seedMainLinks(t, m.pullTestPrimary)
		replica := tickAgainst(t, m)
		if m.index("/api/sync/cloud-links") < 0 {
			t.Fatalf("links were never fetched: %v", m.visited)
		}
		if got := replicaLinkIDs(t, replica); got != "" {
			t.Fatalf("links applied although the admin answer failed: %q", got)
		}
		if v, _, _ := replica.Settings.Get(t.Context(), data.SyncCloudLinksVersionKey); v != "" {
			t.Errorf("version setting %q written", v)
		}
	})
}

// T13: a main older than this change answers 401 (the auth middleware runs
// before any mux 404) or 404 — both quiet, the replica keeps the links it
// got from the join. Any other status (500) still logs an ERROR.
func TestSyncPullTick_OldMainWithoutCloudLinks_7183(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		wantError bool
	}{
		{"401 older main", http.StatusUnauthorized, false},
		{"404 older main", http.StatusNotFound, false},
		{"500 still reported", http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			m := newLinksMain(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/api/sync/cloud-links" {
					http.Error(w, "x", tc.status)
					return true
				}
				return false
			})
			seedMainLinks(t, m.pullTestPrimary)
			replica := newPullTestReplica(t, m.srv.URL)
			if _, err := replica.Db.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'join-time', 'jl', 1, 'x')`); err != nil {
				t.Fatal(err)
			}
			syncPullTick(t.Context(), replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
			if v, _, _ := replica.Settings.Get(t.Context(), "sync.pull_version"); v == "" {
				t.Error("admin bundle not applied")
			}
			if v, _, _ := replica.Settings.Get(t.Context(), "sync.last_contact_at"); v == "" {
				t.Error("main contact not stamped")
			}
			if got := replicaLinkIDs(t, replica); got != "item/join-time=jl" {
				t.Errorf("join-time links changed: %q", got)
			}
			logged := strings.Contains(logs.String(), "cloud links sync pull rejected")
			if logged != tc.wantError {
				t.Errorf("rejected-pull ERROR logged=%v, want %v; log:\n%s", logged, tc.wantError, logs.String())
			}
		})
	}
}
