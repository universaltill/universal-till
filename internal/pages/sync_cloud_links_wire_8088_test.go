package pages

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8088 F5: the cloud-links answer is encoded once per fingerprint,
// gzip-compressed when asked, and a huge bundle logs a (rate-limited) warning.

// rawLinksGet does a GET with an explicit Accept-Encoding and no transparent
// decompression, so the test sees the wire bytes.
func rawLinksGet(t *testing.T, base, query, acceptEnc string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/sync/cloud-links"+query, nil)
	req.Header.Set("Authorization", "Bearer token-abc")
	if acceptEnc != "" {
		req.Header.Set("Accept-Encoding", acceptEnc)
	}
	tr := &http.Transport{DisableCompression: true}
	t.Cleanup(tr.CloseIdleConnections)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func decodeLinksAnswer(t *testing.T, b []byte) cloudLinksBundleResponse {
	t.Helper()
	var env struct {
		Data  cloudLinksBundleResponse `json:"data"`
		Error any                      `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	if env.Error != nil {
		t.Fatalf("error = %v", env.Error)
	}
	return env.Data
}

func countEncodes(t *testing.T) *int {
	t.Helper()
	n := 0
	cloudLinksEncodeHook = func() { n++ }
	t.Cleanup(func() { cloudLinksEncodeHook = nil })
	return &n
}

func TestCloudLinksWire_EncodesOncePerFingerprint_8088(t *testing.T) {
	n := countEncodes(t)
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)

	_, a := rawLinksGet(t, p.server.URL, "?have=stale", "")
	_, b := rawLinksGet(t, p.server.URL, "?have=stale", "")
	if !bytes.Equal(a, b) {
		t.Fatalf("bodies differ:\n%s\n%s", a, b)
	}
	if *n != 1 {
		t.Fatalf("encodes = %d, want 1", *n)
	}
	first := decodeLinksAnswer(t, a)

	if _, err := p.dp.Db.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'cloud-i2', 'local-i2', 1, 'x')`); err != nil {
		t.Fatal(err)
	}
	_, c := rawLinksGet(t, p.server.URL, "?have=stale", "")
	second := decodeLinksAnswer(t, c)
	if *n != 2 || second.Version == first.Version || len(second.Bundle.Links) != 3 {
		t.Fatalf("after change: encodes=%d version %q->%q links=%d", *n, first.Version, second.Version, len(second.Bundle.Links))
	}
}

func TestCloudLinksEndpoint_GzipWhenAccepted_8088(t *testing.T) {
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)

	_, plain := rawLinksGet(t, p.server.URL, "", "")
	resp, zipped := rawLinksGet(t, p.server.URL, "", "gzip")
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("headers = %v", resp.Header)
	}
	if resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("content-type = %q", resp.Header.Get("Content-Type"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		t.Fatal(err)
	}
	unz, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := decodeLinksAnswer(t, unz), decodeLinksAnswer(t, plain); got.Version != want.Version || len(got.Bundle.Links) != 2 || len(want.Bundle.Links) != 2 {
		t.Fatalf("gzip answer %+v != plain %+v", got, want)
	}
}

func TestCloudLinksEndpoint_PlainWithoutAcceptEncoding_8088(t *testing.T) {
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)
	resp, body := rawLinksGet(t, p.server.URL, "", "")
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("Content-Encoding = %q, want none", resp.Header.Get("Content-Encoding"))
	}
	if got := decodeLinksAnswer(t, body); got.Version == "" || len(got.Bundle.Links) != 2 {
		t.Fatalf("answer = %+v", got)
	}
}

func TestCloudLinksEndpoint_UnchangedStaysSmall_8088(t *testing.T) {
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)
	_, b := rawLinksGet(t, p.server.URL, "", "")
	fp := decodeLinksAnswer(t, b).Version

	resp, body := rawLinksGet(t, p.server.URL, "?have="+fp, "gzip")
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("unchanged answer is compressed")
	}
	got := decodeLinksAnswer(t, body)
	if !got.Unchanged || len(got.Bundle.Links) != 0 || got.Version != fp {
		t.Fatalf("answer = %+v", got)
	}
}

func TestCloudLinksPull_GzipRoundTripMirrorsAll_8088(t *testing.T) {
	p := newPullTestPrimary(t)
	tx, err := p.dp.Db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const total = 1200
	for i := 0; i < total; i++ {
		id := strconv.Itoa(i)
		if _, err := tx.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', ?, ?, 1, 'x')`, "c"+id, "l"+id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	replica := newPullTestReplica(t, p.server.URL)
	// Default transport, as an older replica uses: it asks for gzip itself.
	resp, err := fetchCloudLinks(t.Context(), replica, &http.Client{Timeout: 10 * time.Second}, p.server.URL, "token-abc")
	if err != nil || resp == nil {
		t.Fatalf("fetch = %v, %v", resp, err)
	}
	if len(resp.Bundle.Links) != total {
		t.Fatalf("fetched %d links, want %d", len(resp.Bundle.Links), total)
	}
	if !applyCloudLinks(t.Context(), replica, resp) {
		t.Fatal("apply refused")
	}
	var n int
	if err := replica.Db.QueryRow(`SELECT COUNT(*) FROM cloud_links`).Scan(&n); err != nil || n != total {
		t.Fatalf("replica rows = %d (%v), want %d", n, err, total)
	}
}

func TestCloudLinksWire_WarnsOncePerHourWhenLarge_8088(t *testing.T) {
	mk := func(rows int) data.CloudLinksBundle {
		b := data.CloudLinksBundle{}
		for i := 0; i < rows; i++ {
			b.Links = append(b.Links, data.CloudLinkRow{Entity: "item", CloudID: "c" + strconv.Itoa(i), LocalID: "l"})
		}
		return b
	}
	oldRows, oldEvery := cloudLinksWarnRows, cloudLinksWarnEvery
	cloudLinksWarnRows = 5
	t.Cleanup(func() { cloudLinksWarnRows, cloudLinksWarnEvery = oldRows, oldEvery })

	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	logs := captureLogs(t)
	w := &cloudLinksWire{now: func() time.Time { return now }}
	for i := 0; i < 3; i++ {
		if _, _, err := w.body(mk(10), "fp"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "ut-docs#8088"); n != 1 {
		t.Fatalf("warnings = %d, want 1; log:\n%s", n, logs.String())
	}
	now = now.Add(61 * time.Minute)
	if _, _, err := w.body(mk(10), "fp-late"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), "ut-docs#8088"); n != 2 {
		t.Fatalf("warnings after an hour = %d, want 2", n)
	}

	logs2 := captureLogs(t)
	small := &cloudLinksWire{now: func() time.Time { return now }}
	if _, _, err := small.body(mk(2), "s"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs2.String(), "ut-docs#8088") {
		t.Fatalf("small bundle warned: %s", logs2.String())
	}
}

func TestCloudLinksAcceptsGzip_8088(t *testing.T) {
	for h, want := range map[string]bool{
		"":                      false,
		"gzip":                  true,
		"GZIP":                  true,
		"x-gzip":                true,
		"deflate, gzip;q=0.5":   true,
		"gzip;q=0":              false,
		"gzip; q=0.000":         false,
		"identity":              false,
		"br, identity;q=1":      false,
		"*":                     false,
		"gzip;q=bogus":          false,
		"notgzip, br":           false,
		"identity, gzip ;q=1.0": true,
	} {
		if got := acceptsGzip(h); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", h, got, want)
		}
	}
}

func TestCloudLinksEndpoint_PlainWhenGzipRefused_8088(t *testing.T) {
	p := newPullTestPrimary(t)
	seedMainLinks(t, p)
	resp, body := rawLinksGet(t, p.server.URL, "", "gzip;q=0, identity")
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("Content-Encoding = %q for a refused gzip", resp.Header.Get("Content-Encoding"))
	}
	if got := decodeLinksAnswer(t, body); len(got.Bundle.Links) != 2 {
		t.Fatalf("answer = %+v", got)
	}
}
