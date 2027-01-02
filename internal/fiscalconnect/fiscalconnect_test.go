package fiscalconnect

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/hpke"
	"github.com/universaltill/universal-till/internal/logging"
)

const (
	box    = "3f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0c"
	asked  = "4f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0d"
	marker = "MARKER-key-that-must-not-leak"
)

func target(base string) Target {
	return Target{BaseURL: base, Bearer: "device-credential", StoreID: "s1", DeviceID: "d1"}
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestOpen_OnlyWithWhatThisTillAsked(t *testing.T) {
	keys := directivekey.NewAt(filepath.Join(t.TempDir(), "k"))
	rep := keys.Report()
	raw, _ := base64.RawURLEncoding.DecodeString(rep["public_key"])
	pub, err := directivekey.ParsePublic(rep["kid"], rep["public_key"])
	if err != nil || len(raw) != 32 {
		t.Fatal(err)
	}
	seal := func(pt string) string {
		enc, ct, err := hpke.Seal(pub, []byte(Info), []byte("s1\nd1\n"+asked+"\np\nsandbox\n"+box), []byte(pt))
		if err != nil {
			t.Fatal(err)
		}
		return "v1." + rep["kid"] + "." + base64.RawURLEncoding.EncodeToString(enc) + "." + base64.RawURLEncoding.EncodeToString(ct)
	}
	inner := `{"v":1,"provider":"p","environment":"sandbox","account_id":"` + box + `","access_token":"` + marker + `"}`
	good := seal(inner)
	if got, err := Open(keys, good, target(""), "p", box, asked); err != nil || got != marker {
		t.Fatalf("not opened: %v", err)
	}
	for name, open := range map[string]func() (string, error){
		"request": func() (string, error) { return Open(keys, good, target(""), "p", box, box) },
		"box":     func() (string, error) { return Open(keys, good, target(""), "p", asked, asked) },
		"device": func() (string, error) {
			return Open(keys, good, Target{StoreID: "s1", DeviceID: "d2"}, "p", box, asked)
		},
		"shop": func() (string, error) {
			return Open(keys, good, Target{StoreID: "s2", DeviceID: "d1"}, "p", box, asked)
		},
		"till key": func() (string, error) {
			return Open(directivekey.NewAt(filepath.Join(t.TempDir(), "other")), good, target(""), "p", box, asked)
		},
		"too long": func() (string, error) {
			return Open(keys, seal(inner+strings.Repeat(" ", maxPlain)), target(""), "p", box, asked)
		},
		"garbage": func() (string, error) { return Open(keys, "v1."+marker, target(""), "p", box, asked) },
	} {
		if got, err := open(); code(err) != CodeBadAnswer || got != "" || strings.Contains(err.Error(), marker) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// The credential stays with the cloud this till is linked to.
func TestPost_NoRedirectAndNoPlainHTTP(t *testing.T) {
	reached := false
	other := serve(t, func(http.ResponseWriter, *http.Request) { reached = true })
	from := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other, http.StatusTemporaryRedirect) })
	if _, err := New().List(t.Context(), target(from), "p"); err == nil || reached {
		t.Errorf("redirect: %v, followed %v", err, reached)
	}
	for _, base := range []string{"http://cloud.example/api", "", "ftp://cloud.example"} {
		if _, err := New().List(t.Context(), target(base), "p"); code(err) != CodeNotLinked {
			t.Errorf("%q: %v", base, err)
		}
	}
	if _, err := New().List(t.Context(), Target{BaseURL: from}, "p"); code(err) != CodeNotLinked {
		t.Errorf("no credential: %v", err)
	}
}

func TestList_TakesOnlyWhatItCanShow(t *testing.T) {
	answer := ""
	base := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) })
	list := func(a string) (List, error) { answer = a; return New().List(t.Context(), target(base), "p") }

	got, err := list(`{"data":{"state":"ready","environment":"sandbox","cashboxes":[{"cashbox_id":"x"},{"cashbox_id":"` + box + `","description":" a\u202e\n` + strings.Repeat("b", 300) + `"}]}}`)
	if err != nil || len(got.Cashboxes) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if d := got.Cashboxes[0].Description; strings.ContainsAny(d, "\n\u202e") || len([]rune(d)) != maxText+1 {
		t.Errorf("description %q", d)
	}
	for raw, want := range map[string]int64{"12": 12, "null": 0} {
		if got, err := list(`{"data":{"state":"ready","environment":"sandbox","cashboxes":[{"cashbox_id":"` + box + `","outlet_number":` + raw + `}]}}`); err != nil || got.Cashboxes[0].Outlet != want {
			t.Errorf("outlet %s: %+v %v", raw, got, err)
		}
	}
	if got, err := list(`{"data":{"state":"ready","environment":"sandbox","cashboxes":[]}}`); err != nil || got.State != StateNoCashbox {
		t.Errorf("empty: %+v %v", got, err)
	}
	for name, a := range map[string]string{
		"live":     `{"data":{"state":"ready","environment":"production","cashboxes":[{"cashbox_id":"` + box + `"}]}}`,
		"not json": `<html>`,
		"too big":  `{"data":{"state":"ready"}}` + strings.Repeat(" ", maxAnswer),
	} {
		if _, err := list(a); code(err) != CodeBadAnswer {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLogNeverHoldsAnAnswer(t *testing.T) {
	var log bytes.Buffer
	t.Cleanup(logging.CaptureForTest(&log))
	base := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"error":{"code":"` + marker + `","message":"` + marker + `"}}`))
	})
	_, err := New().Key(t.Context(), target(base), nil, "p", box, asked, "")
	if code(err) != CodeBadAnswer || strings.Contains(err.Error()+log.String(), marker) || strings.Contains(log.String(), "device-credential") {
		t.Fatalf("%v, log %q", err, log.String())
	}
}

// testdata/fiscal-credential-v1.json is a byte copy of ut-cloud
// internal/hpke/testdata: the cloud seals exactly this, the till opens it.
func TestSharedVectorOpens(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fiscal-credential-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		SK       string `json:"recipient_sk"`
		KID      string `json:"kid"`
		Store    string `json:"store_external_id"`
		Device   string `json:"device_id"`
		Request  string `json:"request_id"`
		Provider string `json:"provider"`
		Env      string `json:"environment"`
		Cashbox  string `json:"cashbox_id"`
		Token    string `json:"access_token"`
		Info     string `json:"info"`
		Sealed   string `json:"credential_sealed"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Token == "" {
		t.Fatal("vector not read")
	}
	path := filepath.Join(t.TempDir(), "k")
	sk, _ := hex.DecodeString(v.SK)
	if err := os.WriteFile(path, sk, 0o600); err != nil {
		t.Fatal(err)
	}
	keys := directivekey.NewAt(path)
	if kid, ok := keys.CurrentKID(); !ok || kid != v.KID || v.Info != Info || v.Env != Sandbox {
		t.Fatalf("kid %q info %q env %q", kid, v.Info, v.Env)
	}
	got, err := Open(keys, v.Sealed, Target{StoreID: v.Store, DeviceID: v.Device}, v.Provider, v.Cashbox, v.Request)
	if err != nil || got != v.Token {
		t.Fatalf("not opened: %v", err)
	}
}

// No answer in time is not "no internet": the cloud was reached.
func TestKey_NoAnswerInTime(t *testing.T) {
	release := make(chan struct{})
	base := serve(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	c := New()
	if c.http.Timeout != callTimeout || c.key.Timeout != 30*time.Second {
		t.Errorf("waits %s and %s", c.http.Timeout, c.key.Timeout)
	}
	c.http.Timeout, c.key.Timeout = 50*time.Millisecond, 50*time.Millisecond
	if _, err := c.Key(t.Context(), target(base), nil, "p", box, asked, ""); code(err) != CodeTimeout {
		t.Errorf("select: %v", err)
	}
	if _, err := c.List(t.Context(), target(base), "p"); code(err) != CodeTimeout {
		t.Errorf("list: %v", err)
	}
	if _, err := New().List(t.Context(), target("http://127.0.0.1:1"), "p"); code(err) != CodeOffline {
		t.Errorf("not reached: %v", err)
	}
}
