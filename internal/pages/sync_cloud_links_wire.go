package pages

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#8088 F5: the main encodes the cloud-links answer once per bundle
// fingerprint (not once per request) and sends it gzip-compressed when the
// caller accepts it. Every row is still sent on every changed answer, so a
// replica always converges to the full set. A bundle past the thresholds logs
// a warning at most hourly so a huge catalogue becomes visible.

// Thresholds are vars so tests can lower them.
var (
	cloudLinksWarnRows  = 20000
	cloudLinksWarnBytes = 8 << 20
	cloudLinksWarnEvery = time.Hour
)

// cloudLinksEncodeHook is a test seam, called on every real encode.
var cloudLinksEncodeHook func()

type cloudLinksWire struct {
	mu       sync.Mutex
	fp       string
	raw, gz  []byte
	lastWarn time.Time
	now      func() time.Time // nil: clock.Now
}

// body returns the plain and gzip answer for the bundle, encoding only when
// the fingerprint changed. Errors are never cached.
func (c *cloudLinksWire) body(b data.CloudLinksBundle, fp string) (raw, gz []byte, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.raw != nil && c.fp == fp {
		return c.raw, c.gz, nil
	}
	if cloudLinksEncodeHook != nil {
		cloudLinksEncodeHook()
	}
	raw, err = json.Marshal(map[string]any{"data": cloudLinksBundleResponse{Version: fp, Bundle: b}, "error": nil})
	if err != nil {
		return nil, nil, err
	}
	raw = append(raw, '\n') // same bytes json.Encoder wrote
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, nil, err
	}
	if _, err = zw.Write(raw); err != nil {
		return nil, nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, nil, err
	}
	gz = buf.Bytes()
	c.fp, c.raw, c.gz = fp, raw, gz
	c.warnIfLarge(len(b.Links), len(raw), len(gz))
	return raw, gz, nil
}

func (c *cloudLinksWire) warnIfLarge(rows, rawLen, gzLen int) {
	if rows < cloudLinksWarnRows && rawLen < cloudLinksWarnBytes {
		return
	}
	now := clock.Now()
	if c.now != nil {
		now = c.now()
	}
	if !c.lastWarn.IsZero() && now.Sub(c.lastWarn) < cloudLinksWarnEvery {
		return
	}
	c.lastWarn = now
	logging.L().Warnf("cloud links: bundle is large (%d links, %d bytes, %d gzip) — every change re-sends it to each replica (ut-docs#8088)", rows, rawLen, gzLen)
}

// acceptsGzip reports whether the Accept-Encoding header names gzip (or
// x-gzip) with a non-zero quality. A bare substring test would also send gzip
// for "gzip;q=0", which a client uses to refuse it (RFC 9110 §12.5.3). "*" is
// not taken as consent: plain JSON is always a valid answer.
func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		coding, params, _ := strings.Cut(part, ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "x-gzip" {
			continue
		}
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil {
					f = 0
				}
				q = f
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

// writeCloudLinks writes the cached answer, gzip when the caller accepts it.
func writeCloudLinks(w http.ResponseWriter, r *http.Request, raw, gz []byte) {
	w.Header().Set("Content-Type", "application/json")
	out := raw
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		out = gz
	}
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
