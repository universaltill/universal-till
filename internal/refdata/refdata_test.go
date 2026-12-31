package refdata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// A fake cloud serving fixture packs (the real route is not reachable in tests).
type fakeCloud struct {
	mu        sync.Mutex
	packs     map[string][]byte // id -> gz bytes
	sums      map[string]string
	manifests int
	m304      int
	hits      []string // "GET /packs/GB range=bytes=N-"
	cutOnce   map[string]bool
	status    int    // when set, every request answers it
	code      string // its error code; "" = refdata_not_built
	retry     string
	badSum    bool
	gone      map[string]bool // listed in the manifest, pack route answers 404
	version   string
}

func newFake(t *testing.T) (*fakeCloud, *httptest.Server) {
	f := &fakeCloud{packs: map[string][]byte{}, sums: map[string]string{}, cutOnce: map[string]bool{}, version: "v1"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeCloud) add(t *testing.T, id string, meta map[string]string, stmts ...string) {
	gz, sum := testsupport.TempRefPack(t, meta, stmts...)
	f.packs[id], f.sums[id] = gz, sum
}

func (f *fakeCloud) manifest() []byte {
	m := Manifest{SchemaVersion: 1, Version: f.version, MinIntervalSeconds: 86400, RetryAfterSeconds: 300}
	ids := []string{"base"}
	for id := range f.packs {
		if id != "base" {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if _, ok := f.packs[id]; !ok {
			continue
		}
		p := Pack{ID: id, Kind: "country", Country: id, Size: int64(len(f.packs[id])), SHA256: f.sums[id], RegionLevel: 1, HasRegions: true}
		if id == "base" {
			p.Kind, p.Country = "base", ""
		}
		if f.badSum {
			p.SHA256 = strings.Repeat("0", 64)
		}
		m.Packs = append(m.Packs, p)
	}
	b, _ := json.Marshal(map[string]any{"data": m, "error": nil})
	return b
}

func (f *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Query().Get("store_id") != "store-1" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.status != 0 {
		if f.retry != "" {
			w.Header().Set("Retry-After", f.retry)
		}
		w.WriteHeader(f.status)
		code := f.code
		if code == "" {
			code = "refdata_not_built"
		}
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + code + `","message":"x"}}`))
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/v1/refdata/manifest"):
		f.manifests++
		b := f.manifest()
		etag := fmt.Sprintf(`"m-%s-%d"`, f.version, len(b))
		if r.Header.Get("If-None-Match") == etag {
			f.m304++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	case strings.Contains(r.URL.Path, "/v1/refdata/packs/"):
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		gz, ok := f.packs[id]
		if !ok || f.gone[id] {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"pack_not_found","message":"x"}}`))
			return
		}
		f.hits = append(f.hits, id+" range="+r.Header.Get("Range")+" ifrange="+r.Header.Get("If-Range"))
		w.Header().Set("ETag", `"`+f.sums[id]+`"`)
		w.Header().Set("Content-Type", "application/gzip")
		if f.cutOnce[id] && r.Header.Get("Range") == "" {
			f.cutOnce[id] = false
			w.Header().Set("Content-Length", fmt.Sprint(len(gz)))
			_, _ = w.Write(gz[:len(gz)/2]) // connection closes short: a partial file stays
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(gz)))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func baseMeta() map[string]string {
	return map[string]string{"schema_version": "1", "kind": "base", "version": "v1"}
}
func gbMeta() map[string]string {
	return map[string]string{"schema_version": "1", "kind": "country", "country": "GB", "version": "v1", "region_level": "2", "has_regions": "true", "postcode_scope": "outward"}
}

func newSyncer(t *testing.T, srv *httptest.Server, countries ...string) *Syncer {
	st := &Store{Dir: t.TempDir()}
	return &Syncer{
		Store: st,
		Conn: func() *Client {
			return &Client{HTTP: srv.Client(), Endpoint: srv.URL + "/api", StoreID: "store-1", Token: "tok"}
		},
		Countries: func() []string { return countries },
		Validate:  data.ValidateRefPack,
		Now:       time.Now,
	}
}

func TestSync_BaseFirstThenCountry_VerifiedInstalledAndReadOnly(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta(), `INSERT INTO ref_country_name VALUES ('en','GB','United Kingdom')`)
	f.add(t, "GB", gbMeta(), `INSERT INTO ref_city VALUES (1,'GB','London','London','ENG','','',51.5,-0.1,9000000)`)
	f.add(t, "FR", map[string]string{"schema_version": "1", "kind": "country", "country": "FR", "version": "v1"})
	s := newSyncer(t, srv, "gb")
	next := s.Step(context.Background())
	if len(f.hits) != 2 || !strings.HasPrefix(f.hits[0], "base ") || !strings.HasPrefix(f.hits[1], "GB ") {
		t.Fatalf("downloads = %v, want base then GB only", f.hits)
	}
	if !s.Store.Available("base") || !s.Store.Available("GB") || s.Store.Available("FR") {
		t.Fatal("base and GB installed, FR not")
	}
	if next < time.Hour {
		t.Fatalf("next = %v", next)
	}
	db, err := data.OpenRefPack(s.Store.PackPath("GB"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM ref_city`); err == nil {
		t.Fatal("a pack must be opened read-only")
	}
	// Within min_interval nothing is asked again.
	s.Step(context.Background())
	if f.manifests != 1 || len(f.hits) != 2 {
		t.Fatalf("manifest asked %d times, downloads %d", f.manifests, len(f.hits))
	}
	if _, err := os.Stat(s.Store.DownloadPath("GB")); err == nil {
		t.Fatal("the part file is removed after install")
	}
}

func TestSync_ManifestRevalidatedWith304AndOnlyChangedPacksFetched(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	f.add(t, "GB", gbMeta())
	s := newSyncer(t, srv, "GB")
	s.Step(context.Background())
	_ = s.Store.Update(func(x *State) { x.ManifestAt = time.Now().Add(-48 * time.Hour) })
	s.Step(context.Background())
	if f.manifests != 2 || f.m304 != 1 || len(f.hits) != 2 {
		t.Fatalf("manifests=%d 304s=%d downloads=%d, want 2/1/2", f.manifests, f.m304, len(f.hits))
	}
	// A changed GB pack is the only one fetched again.
	f.add(t, "GB", gbMeta(), `INSERT INTO ref_city VALUES (2,'GB','Leeds','Leeds','ENG','','',53.8,-1.5,500000)`)
	f.version = "v2"
	_ = s.Store.Update(func(x *State) { x.ManifestAt = time.Now().Add(-48 * time.Hour) })
	s.Step(context.Background())
	if len(f.hits) != 3 || !strings.HasPrefix(f.hits[2], "GB ") {
		t.Fatalf("downloads = %v", f.hits)
	}
}

func TestSync_ResumesAnInterruptedDownloadWithRange(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta(), `INSERT INTO ref_country_name VALUES ('en','GB','United Kingdom')`)
	f.cutOnce["base"] = true
	s := newSyncer(t, srv)
	if d := s.Step(context.Background()); d > 10*time.Minute {
		t.Fatalf("a cut download retries soon, got %v", d)
	}
	if s.Store.Available("base") {
		t.Fatal("a half file must never be installed")
	}
	st, err := os.Stat(s.Store.DownloadPath("base"))
	if err != nil || st.Size() == 0 {
		t.Fatalf("part file kept for resume: %v", err)
	}
	s.fails = 0
	s.Step(context.Background())
	last := f.hits[len(f.hits)-1]
	if !s.Store.Available("base") || !strings.Contains(last, "range=bytes=") || !strings.Contains(last, `ifrange="`+f.sums["base"]+`"`) {
		t.Fatalf("resume: installed=%v last request %q", s.Store.Available("base"), last)
	}
}

func TestSync_WrongSha256IsRefusedAndNothingInstalled(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	f.badSum = true
	s := newSyncer(t, srv)
	s.Step(context.Background())
	if s.Store.Available("base") {
		t.Fatal("a pack that does not match the manifest must not be installed")
	}
	if _, err := os.Stat(s.Store.DownloadPath("base")); err == nil {
		t.Fatal("the bad download is removed")
	}
}

func TestSync_UnknownSchemaIsRefused(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", map[string]string{"schema_version": "2", "kind": "base"})
	s := newSyncer(t, srv)
	s.Step(context.Background())
	if s.Store.Available("base") {
		t.Fatal("a pack with an unknown schema_version must be refused")
	}
}

func TestSync_BackoffRetryAfterAndNotBuilt(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	s := newSyncer(t, srv)
	f.status, f.retry = http.StatusTooManyRequests, "30"
	if d := s.Step(context.Background()); d != 30*time.Second {
		t.Fatalf("429 Retry-After 30 -> %v", d)
	}
	f.status, f.retry = http.StatusServiceUnavailable, "3600"
	if d := s.Step(context.Background()); d != 24*time.Hour {
		t.Fatalf("503 refdata_not_built -> %v, want a day", d)
	}
	f.status, f.retry = http.StatusInternalServerError, ""
	s.fails = 0
	d1 := s.Step(context.Background())
	d2 := s.Step(context.Background())
	if d1 < 150*time.Second || d1 > 300*time.Second || d2 < 300*time.Second || d2 > 600*time.Second {
		t.Fatalf("5xx backoff 300s doubling with jitter: %v then %v", d1, d2)
	}
	if st := s.Status(); st.LastError == "" || st.State != "" {
		t.Fatalf("status = %+v", st)
	}
}

// ut-docs#8845: while the cloud has no reference data a till asks once a day,
// whatever the answer is called; an answer that says "in 5 minutes" is followed
// at first, then less and less often.
func TestSync_NoReferenceDataIsAskedLessAndLessUpToADay(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name, code, retry string
		status            int
	}{
		{"switch off", "refdata_disabled", "", http.StatusNotFound},
		{"nothing published", "refdata_not_built", "3600", http.StatusServiceUnavailable},
	} {
		f, srv := newFake(t)
		f.status, f.code, f.retry = c.status, c.code, c.retry
		s := newSyncer(t, srv)
		for i := 0; i < 2; i++ {
			if d := s.Step(context.Background()); d != day {
				t.Errorf("%s, answer %d: next question in %v, want a day", c.name, i+1, d)
			}
		}
	}

	f, srv := newFake(t)
	f.status, f.code, f.retry = http.StatusServiceUnavailable, "refdata_unavailable", "300"
	s := newSyncer(t, srv)
	if d := s.Step(context.Background()); d != 5*time.Minute {
		t.Fatalf("first refdata_unavailable: %v, want the server's Retry-After", d)
	}
	asked, total := 1, 5*time.Minute
	for total < 7*day {
		d := s.Step(context.Background())
		if d < 5*time.Minute || d > day {
			t.Fatalf("wait %v is below Retry-After or over a day", d)
		}
		asked++
		total += d
	}
	if asked > 25 {
		t.Fatalf("asked %d times in the first week, want the wait to grow to a day", asked)
	}

	// One good answer starts the count again.
	f.add(t, "base", baseMeta())
	f.status = 0
	s.Step(context.Background())
	f.status = http.StatusServiceUnavailable
	_ = s.Store.Update(func(x *State) { x.ManifestAt = time.Time{} })
	if d := s.Step(context.Background()); d != 5*time.Minute {
		t.Fatalf("after a success the first failure waits %v, want Retry-After again", d)
	}
}

func TestSync_NoCredentialOrBusyTillDoesNothing(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	s := newSyncer(t, srv)
	s.Idle = func() bool { return false }
	s.Step(context.Background())
	if f.manifests != 0 {
		t.Fatal("a busy till is not asked anything")
	}
	s.Idle = nil
	s.Conn = func() *Client { return nil }
	s.Step(context.Background())
	if f.manifests != 0 {
		t.Fatal("no credential, no request")
	}
}

func TestStore_PinnedAndBaseNeverEvicted_OthersLRUCappedAtEight(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	base := time.Now()
	_ = os.MkdirAll(st.Dir+"/dl", 0o700)
	put := func(c string, i int, pinned string) {
		tmp := st.DownloadPath(c) + ".tmp"
		if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := st.Install(c, tmp, Pack{SHA256: "s", Size: 1}, "v", base.Add(time.Duration(i)*time.Hour), pinned); err != nil {
			t.Fatal(err)
		}
	}
	put("base", 0, "AA")
	for i, c := range []string{"AA", "BB", "CC", "DD", "EE", "FF", "GG", "HH", "II", "JJ", "KK", "LL"} {
		put(c, i+1, "AA") // AA is the oldest, yet pinned
	}
	if !st.Available("base") || !st.Available("AA") {
		t.Fatal("base and the pinned shop country are never evicted")
	}
	n := 0
	for _, c := range []string{"BB", "CC", "DD", "EE", "FF", "GG", "HH", "II", "JJ", "KK", "LL"} {
		if st.Available(c) {
			n++
		}
	}
	if n != MaxCountryPacks || st.Available("BB") || st.Available("CC") || st.Available("DD") || !st.Available("LL") {
		t.Fatalf("others kept = %d (want %d), oldest three evicted", n, MaxCountryPacks)
	}
}

func TestRequest_PickedCountryIsQueuedDownloadedAndInstalledWithoutIdleWait(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	f.add(t, "GB", gbMeta())
	f.add(t, "FR", map[string]string{"schema_version": "1", "kind": "country", "country": "FR", "version": "v1", "region_level": "1", "has_regions": "true"},
		`INSERT INTO ref_city VALUES (1,'FR','Lyon','Lyon','ARA','','',45.7,4.8,500000)`)
	s := newSyncer(t, srv, "GB")
	s.Idle = func() bool { return false } // a busy till: only a request may download
	s.Step(context.Background())
	if f.manifests != 0 {
		t.Fatal("busy and nothing asked: no request")
	}
	if !s.Request("fr") || !s.Request("FR") {
		t.Fatal("a country without a pack is queued (twice is the same job)")
	}
	s.Step(context.Background())
	if !s.Store.Available("FR") || !s.Store.Available("base") {
		t.Fatalf("FR and base installed: %v", f.hits)
	}
	if s.Store.Available("GB") {
		t.Fatal("the shop-country pack waits for an idle till")
	}
	cs, err := data.NewRefReader().Cities(context.Background(), s.Store.PackPath("FR"), "FR", "en", "", "Ly", 5)
	if err != nil || len(cs) != 1 || cs[0].Name != "Lyon" {
		t.Fatalf("the city helper switches on for FR once its pack lands: %v %v", cs, err)
	}
	if len(s.requestedList()) != 0 || s.Request("FR") {
		t.Fatal("an installed pack is not queued again")
	}
}

func TestRequest_404IsRememberedFor24hAndNotAskedAgain(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	s := newSyncer(t, srv)
	s.Request("ZZ")
	s.Step(context.Background()) // not in the manifest
	if !s.Store.IsMissing("ZZ", time.Now()) || s.Request("ZZ") {
		t.Fatal("ZZ is remembered as having no pack")
	}
	// A manifest that lists it but whose pack route answers 404.
	f.add(t, "QQ", map[string]string{"schema_version": "1", "kind": "country", "country": "QQ", "version": "v1"})
	f.gone = map[string]bool{"QQ": true}
	_ = s.Store.Update(func(x *State) { x.ManifestAt = time.Time{} })
	s.Request("QQ")
	s.Step(context.Background())
	hits := len(f.hits)
	if !s.Store.IsMissing("QQ", time.Now()) || s.Request("QQ") || len(s.requestedList()) != 0 {
		t.Fatal("a 404 pack is remembered and dropped from the queue")
	}
	s.Step(context.Background())
	if len(f.hits) != hits {
		t.Fatal("a remembered country is not asked again")
	}
	if s.Store.IsMissing("ZZ", time.Now().Add(25*time.Hour)) {
		t.Fatal("the memory ends after 24 hours")
	}
}

func TestRequest_RateLimitedPerHour(t *testing.T) {
	f, srv := newFake(t)
	f.add(t, "base", baseMeta())
	for _, c := range []string{"AA", "BB", "CC", "DD"} {
		f.add(t, c, map[string]string{"schema_version": "1", "kind": "country", "country": c, "version": "v1"})
	}
	s := newSyncer(t, srv)
	s.MaxPerHour = 3
	for _, c := range []string{"AA", "BB", "CC", "DD"} {
		s.Request(c)
	}
	wait := s.Step(context.Background())
	if len(f.hits) != 3 || s.Store.Available("DD") {
		t.Fatalf("3 downloads per hour (base, AA, BB), got %v", f.hits)
	}
	if wait < 50*time.Minute || wait > 61*time.Minute {
		t.Fatalf("wait until the window opens = %v", wait)
	}
	if got := s.requestedList(); len(got) != 2 {
		t.Fatalf("CC and DD stay queued: %v", got)
	}
}
