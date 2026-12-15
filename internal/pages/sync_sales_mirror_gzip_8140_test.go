package pages

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ut-docs#8140: the sales mirror page decides gzip with the same
// Accept-Encoding parser as cloud links, so a coding refused with q=0 is
// never sent, and Vary is set on every answer (the body depends on the
// header either way).
func TestWriteSalesMirrorData_AcceptEncoding_8140(t *testing.T) {
	cases := []struct {
		accept string
		gz     bool
	}{
		{"", false},
		{"gzip", true},
		{"x-gzip", true},
		{"deflate, gzip;q=0.5", true},
		{"gzip;q=0", false},
		{"gzip;q=0, identity", false},
		{"gzip; q=0.000", false},
		{"notgzip, br", false},
	}
	for _, c := range cases {
		t.Run(c.accept, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/sync/sales-mirror", nil)
			if c.accept != "" {
				r.Header.Set("Accept-Encoding", c.accept)
			}
			w := httptest.NewRecorder()
			writeSalesMirrorData(w, r, map[string]any{"head_seq": 7})

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d", w.Code)
			}
			if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("Vary = %q, want Accept-Encoding", got)
			}
			var body io.Reader = bytes.NewReader(w.Body.Bytes())
			if c.gz {
				if ce := w.Header().Get("Content-Encoding"); ce != "gzip" {
					t.Fatalf("Content-Encoding = %q, want gzip", ce)
				}
				zr, err := gzip.NewReader(body)
				if err != nil {
					t.Fatalf("gzip reader: %v", err)
				}
				body = zr
			} else if ce := w.Header().Get("Content-Encoding"); ce != "" {
				t.Fatalf("Content-Encoding = %q for %q, want none", ce, c.accept)
			}
			var env struct {
				Data  map[string]int `json:"data"`
				Error any            `json:"error"`
			}
			if err := json.NewDecoder(body).Decode(&env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Data["head_seq"] != 7 || env.Error != nil {
				t.Fatalf("envelope = %+v", env)
			}
		})
	}
}
