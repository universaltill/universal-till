package pages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The receipt logo from my. (ut-docs#3387): picture, place and whether it
// prints, all or nothing, and never over a change the owner did not see.

type logoReport struct {
	SHA256   string `json:"sha256"`
	Position string `json:"position"`
	Show     bool   `json:"show"`
}

func readLogoReport(t *testing.T, d *common.Deps) logoReport {
	t.Helper()
	b, err := json.Marshal(remoteReceiptLogoReport(t.Context(), d))
	if err != nil {
		t.Fatal(err)
	}
	var out logoReport
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func logoPicture(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, h/2, color.Black)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// serving answers the cloud's picture route with body.
func serving(t *testing.T, body []byte) context.Context {
	return cloudsync.WithImageFetch(t.Context(), func(_ context.Context, sha string) ([]byte, error) {
		if sha != shaOf(body) {
			return nil, errors.New("not this picture")
		}
		return body, nil
	})
}

func wantLogoRefusal(t *testing.T, err error, key string) {
	t.Helper()
	var re *cloudsync.ReasonError
	if !errors.As(err, &re) || re.Key != key {
		t.Fatalf("err = %v, want the refusal %s", err, key)
	}
}

func TestReceiptLogo3387_SetMoveHideRemove(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	if r := readLogoReport(t, d); r != (logoReport{Position: "center"}) {
		t.Fatalf("untouched till reports %+v", r)
	}
	pic := logoPicture(t, 40, 20)
	ctx := serving(t, pic)
	if _, err := cloudSetReceiptLogo(ctx, d, cloudsync.ShopSetupPayload{
		"position": "left", "show": true, "sha256": shaOf(pic),
		"expect_sha256": "", "expect_position": "center", "expect_show": false,
	}); err != nil {
		t.Fatal(err)
	}
	if r := readLogoReport(t, d); r != (logoReport{SHA256: shaOf(pic), Position: "left", Show: true}) {
		t.Fatalf("after setting: %+v", r)
	}
	// The till's own printing reads the same picture and place.
	rd := receiptDesignFromSettings(ctx, d)
	if rd.LogoAlign != "left" || !rd.ShowLogo || receiptLogoRaster(rd) == nil {
		t.Fatalf("the receipt does not print it: %+v", rd)
	}
	// Move and hide it: the picture stays, nothing is downloaded.
	if _, err := cloudSetReceiptLogo(t.Context(), d, cloudsync.ShopSetupPayload{
		"position": "right", "show": false,
		"expect_sha256": shaOf(pic), "expect_position": "left", "expect_show": true,
	}); err != nil {
		t.Fatal(err)
	}
	if r := readLogoReport(t, d); r != (logoReport{SHA256: shaOf(pic), Position: "right"}) {
		t.Fatalf("after moving: %+v", r)
	}
	// Remove it: no file is left behind.
	if _, err := cloudSetReceiptLogo(t.Context(), d, cloudsync.ShopSetupPayload{
		"position": "right", "show": false, "clear": true,
		"expect_sha256": shaOf(pic), "expect_position": "right", "expect_show": false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(receiptLogoPath()); !os.IsNotExist(err) {
		t.Fatalf("the file is still there: %v", err)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cloud_receipt_logo_set' AND actor_id = 'system'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("audit rows = %d, %v; want 3", n, err)
	}
}

// Someone changed the logo at the till after the owner opened the page.
func TestReceiptLogo3387_NeverOverwritesUnseenChange(t *testing.T) {
	pic := logoPicture(t, 40, 20)
	base := func() cloudsync.ShopSetupPayload {
		return cloudsync.ShopSetupPayload{
			"position": "left", "show": true, "sha256": shaOf(pic),
			"expect_sha256": "", "expect_position": "center", "expect_show": false,
		}
	}
	for name, change := range map[string]func(cloudsync.ShopSetupPayload){
		"picture": func(p cloudsync.ShopSetupPayload) { p["expect_sha256"] = shaOf([]byte("other")) },
		"place":   func(p cloudsync.ShopSetupPayload) { p["expect_position"] = "right" },
		"shown":   func(p cloudsync.ShopSetupPayload) { p["expect_show"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			p := base()
			change(p)
			_, err := cloudSetReceiptLogo(serving(t, pic), d, p)
			wantLogoRefusal(t, err, receiptLogoChanged)
			if r := readLogoReport(t, d); r != (logoReport{Position: "center"}) {
				t.Fatalf("something was written: %+v", r)
			}
		})
	}
	// The same message again, after the till already did it, is not a conflict.
	d := newCloudSyncTestDeps(t)
	for range 2 {
		if _, err := cloudSetReceiptLogo(serving(t, pic), d, base()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReceiptLogo3387_RefusesBadMessages(t *testing.T) {
	pic := logoPicture(t, 40, 20)
	for name, change := range map[string]func(cloudsync.ShopSetupPayload){
		"unknown place":      func(p cloudsync.ShopSetupPayload) { p["position"] = "top" },
		"no show":            func(p cloudsync.ShopSetupPayload) { delete(p, "show") },
		"no expected value":  func(p cloudsync.ShopSetupPayload) { delete(p, "expect_sha256") },
		"no expected place":  func(p cloudsync.ShopSetupPayload) { delete(p, "expect_position") },
		"no expected switch": func(p cloudsync.ShopSetupPayload) { delete(p, "expect_show") },
		"bad sha":            func(p cloudsync.ShopSetupPayload) { p["sha256"] = "../../etc/passwd" },
		"set and remove":     func(p cloudsync.ShopSetupPayload) { p["clear"] = true },
		"show without logo":  func(p cloudsync.ShopSetupPayload) { delete(p, "sha256"); p["clear"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			p := cloudsync.ShopSetupPayload{
				"position": "left", "show": true, "sha256": shaOf(pic),
				"expect_sha256": "", "expect_position": "center", "expect_show": false,
			}
			change(p)
			_, err := cloudSetReceiptLogo(serving(t, pic), d, p)
			wantLogoRefusal(t, err, receiptLogoInvalid)
			if r := readLogoReport(t, d); r != (logoReport{Position: "center"}) {
				t.Fatalf("something was written: %+v", r)
			}
		})
	}
}

// What arrives is checked again here: no picture, an SVG with a script, and a
// file that is a picture but too large for the printer path.
func TestReceiptLogo3387_ChecksThePicture(t *testing.T) {
	// Few pixels, but an edge over the limit; all black, so only its size refuses it.
	long := image.NewGray(image.Rect(0, 0, receiptLogoMaxEdge+1, 8))
	var longPNG bytes.Buffer
	if err := png.Encode(&longPNG, long); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{
		"long": longPNG.Bytes(),
		"text": []byte("not a picture"),
		"svg":  []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"bomb": newOversizedPNGBytes(t),
		// A good picture that carries megabytes of something else: it would be read at every receipt.
		"heavy": append(logoPicture(t, 40, 20), make([]byte, receiptLogoMaxBytes)...),
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			_, err := cloudSetReceiptLogo(serving(t, body), d, cloudsync.ShopSetupPayload{
				"position": "left", "show": true, "sha256": shaOf(body),
				"expect_sha256": "", "expect_position": "center", "expect_show": false,
			})
			wantLogoRefusal(t, err, receiptLogoUnreadable)
			if r := readLogoReport(t, d); r != (logoReport{Position: "center"}) {
				t.Fatalf("something was written: %+v", r)
			}
		})
	}
}

// Only the shop's main till takes it: the logo's settings are shop-wide.
func TestReceiptLogo3387_AdditionalTillRefuses(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://main.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetReceiptLogo(t.Context(), d, cloudsync.ShopSetupPayload{
		"position": "left", "show": false, "expect_sha256": "", "expect_position": "center", "expect_show": false,
	}); err == nil {
		t.Fatal("an additional till changed the shop's logo")
	}
}

// The picture is stored first. When its settings cannot be, the picture before
// it comes back, or no picture when there was none.
func TestReceiptLogo3387_PutsThePictureBack(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	set := func(pic []byte, expect logoReport) error {
		_, err := cloudSetReceiptLogo(serving(t, pic), d, cloudsync.ShopSetupPayload{
			"position": "left", "show": true, "sha256": shaOf(pic),
			"expect_sha256": expect.SHA256, "expect_position": expect.Position, "expect_show": expect.Show,
		})
		return err
	}
	block := func() {
		t.Helper()
		for _, q := range []string{
			`CREATE TRIGGER no_logo_ins BEFORE INSERT ON settings WHEN NEW.key LIKE 'receipt.%' BEGIN SELECT RAISE(ABORT, 'full'); END`,
			`CREATE TRIGGER no_logo_upd BEFORE UPDATE ON settings WHEN NEW.key LIKE 'receipt.%' BEGIN SELECT RAISE(ABORT, 'full'); END`,
		} {
			if _, err := d.Db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	first, second := logoPicture(t, 40, 20), logoPicture(t, 60, 20)
	none := logoReport{Position: "center"}
	block()
	if err := set(first, none); err == nil {
		t.Fatal("the settings were written")
	}
	if r := readLogoReport(t, d); r != none {
		t.Fatalf("a picture was left behind: %+v", r)
	}
	if _, err := d.Db.Exec(`DROP TRIGGER no_logo_ins; DROP TRIGGER no_logo_upd`); err != nil {
		t.Fatal(err)
	}
	if err := set(first, none); err != nil {
		t.Fatal(err)
	}
	was := readLogoReport(t, d)
	block()
	if err := set(second, was); err == nil {
		t.Fatal("the settings were written")
	}
	if r := readLogoReport(t, d); r != was || r.SHA256 != shaOf(first) {
		t.Fatalf("the old picture is gone: %+v, want %+v", r, was)
	}
}

// Somebody saves at the till while the cloud's picture is still on its way
// (up to a minute): that is the newer choice, and it stays.
func TestReceiptLogo3387_ChangeDuringTheDownloadStays(t *testing.T) {
	mine, theirs := logoPicture(t, 60, 20), logoPicture(t, 40, 20)
	for name, change := range map[string]func(*testing.T, *common.Deps) logoReport{
		"picture": func(t *testing.T, _ *common.Deps) logoReport {
			if err := writeReceiptLogo(receiptLogoPath(), mine); err != nil {
				t.Fatal(err)
			}
			return logoReport{SHA256: shaOf(mine), Position: "center"}
		},
		"place": func(t *testing.T, d *common.Deps) logoReport {
			if err := d.Settings.Set(t.Context(), keyReceiptLogoAlign, "right"); err != nil {
				t.Fatal(err)
			}
			return logoReport{Position: "right"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			var want logoReport
			ctx := cloudsync.WithImageFetch(t.Context(), func(context.Context, string) ([]byte, error) {
				want = change(t, d)
				return theirs, nil
			})
			_, err := cloudSetReceiptLogo(ctx, d, cloudsync.ShopSetupPayload{
				"position": "left", "show": true, "sha256": shaOf(theirs),
				"expect_sha256": "", "expect_position": "center", "expect_show": false,
			})
			var r *cloudsync.ReasonError
			if !errors.As(err, &r) || r.Key != receiptLogoChanged {
				t.Errorf("err = %v", err)
			}
			if got := readLogoReport(t, d); got != want {
				t.Errorf("the till's own change is gone: %+v, want %+v", got, want)
			}
		})
	}
}

// The designer's upload and remove wait while a change from my. is written.
func TestReceiptLogo3387_DesignerWaitsForTheWrite(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReceiptDesignerTestDeps(t)
	for name, send := range map[string]func() *http.Request{
		"upload": func() *http.Request { return logoUploadRequest(t, nil, logoPicture(t, 40, 20)) },
		"remove": func() *http.Request { return logoUploadRequest(t, map[string]string{"remove": "1"}, nil) },
	} {
		done := make(chan int, 1)
		req := send()
		receiptLogoMu.Lock()
		go func() {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			done <- rec.Code
		}()
		select {
		case code := <-done:
			t.Errorf("%s did not wait (%d)", name, code)
			receiptLogoMu.Unlock()
			continue
		case <-time.After(300 * time.Millisecond):
		}
		receiptLogoMu.Unlock()
		if code := <-done; code != http.StatusOK {
			t.Errorf("%s: %d", name, code)
		}
	}
}
