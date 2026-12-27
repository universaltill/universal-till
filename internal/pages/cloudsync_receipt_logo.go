package pages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// The receipt logo from my. (ut-docs#3387): the picture, its place and
// whether it prints, in one change. The rules are the receipt designer's own.

const (
	receiptLogoInvalid    = "receipt_logo.error.invalid"
	receiptLogoChanged    = "receipt_logo.error.changed"
	receiptLogoUnreadable = "receipt_logo.error.unreadable"

	receiptLogoPublicPath = "/public/assets/logo/receipt-logo.png"
)

// receiptLogoMaxBytes is above any picture of receiptLogoMaxEdge squared
// without extra data in the file (4 bytes a pixel).
const receiptLogoMaxBytes = 5 << 20

// receiptLogoMu is held while the logo file is replaced: here from the last
// comparison to the end of the write, and by the designer's upload and remove.
var receiptLogoMu sync.Mutex

// receiptLogoState is the till's logo now, and what a change asks for.
type receiptLogoState struct {
	SHA256   string `json:"sha256"` // of the stored file, "" = none
	Position string `json:"position"`
	Show     bool   `json:"show"`
}

func currentReceiptLogo(ctx context.Context, d *common.Deps) receiptLogoState {
	rd := receiptDesignFromSettings(ctx, d)
	return receiptLogoState{SHA256: cloudsync.ServedImageSHA256(receiptLogoPublicPath), Position: rd.LogoAlign, Show: rd.ShowLogo}
}

// remoteReceiptLogoReport is the check-in report of `receipt_logo`.
func remoteReceiptLogoReport(ctx context.Context, d *common.Deps) any {
	return currentReceiptLogo(ctx, d)
}

func receiptLogoRefusal(key, msg string) error {
	return &cloudsync.ReasonError{Key: key, Message: msg}
}

// cloudSetReceiptLogo applies set_receipt_logo: {position, show, sha256? |
// clear?, expect_sha256, expect_position, expect_show}. No sha256 and no clear
// keeps the picture. The expected values are what the owner saw; when the till
// holds something else, nothing is written. All of it or nothing.
func cloudSetReceiptLogo(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	want, expect, sha, err := readReceiptLogoChange(p)
	if err != nil {
		return "", err
	}
	now := currentReceiptLogo(ctx, d)
	if sha == nil {
		want.SHA256 = now.SHA256
	}
	if want == now {
		return "", nil // done already: the same message delivered again
	}
	if now != expect {
		return "", receiptLogoRefusal(receiptLogoChanged, "the receipt logo was changed since; nothing was written")
	}
	if want.Show && want.SHA256 == "" {
		return "", receiptLogoRefusal(receiptLogoInvalid, "there is no logo to print")
	}
	var raw []byte
	if want.SHA256 != "" && want.SHA256 != now.SHA256 {
		if raw, err = fetchReceiptLogo(ctx, want.SHA256); err != nil {
			return "", err
		}
	}
	// The download can take a minute: what somebody saved at the till meanwhile
	// is the newer choice. The two settings have other writers (an additional
	// till, the assistant), so they are compared again in their own write.
	receiptLogoMu.Lock()
	defer receiptLogoMu.Unlock()
	changed := receiptLogoRefusal(receiptLogoChanged, "the receipt logo was changed since; nothing was written")
	seen := map[string]string{}
	for _, k := range []string{keyReceiptLogoAlign, keyReceiptShowLogo} {
		if seen[k], _, err = d.Settings.Get(ctx, k); err != nil {
			return "", err
		}
	}
	if currentReceiptLogo(ctx, d) != now {
		return "", changed
	}
	undo := func() {}
	if want.SHA256 != now.SHA256 {
		if undo, err = storeReceiptLogo(raw); err != nil {
			return "", err
		}
	}
	kv := map[string]string{keyReceiptLogoAlign: want.Position, keyReceiptShowLogo: "false"}
	if want.Show {
		kv[keyReceiptShowLogo] = "true"
	}
	// settings-write:allow set_receipt_logo from my.: requirePrimaryDirective above keeps these shop-wide keys on the main till
	if err := d.Settings.SetManyIfSame(ctx, kv, seen); err != nil {
		undo()
		if errors.Is(err, data.ErrSettingChanged) {
			return "", changed
		}
		return "", err
	}
	auditCloudDirective(ctx, d, "settings", "receipt", "cloud_receipt_logo_set", map[string]any{"old": now, "new": want, "via": "cloud"})
	d.NudgeLink(fleetlink.ScopeAdmin)
	return "", nil
}

// readReceiptLogoChange reads the message; sha is nil when it keeps the
// picture and "" when it removes it.
func readReceiptLogoChange(p cloudsync.ShopSetupPayload) (want, expect receiptLogoState, sha *string, err error) {
	bad := receiptLogoRefusal(receiptLogoInvalid, "the receipt logo change has the wrong form")
	pos, ok1 := p.Str("position")
	show, ok2 := p.Bool("show")
	sum, ok3 := p.Str("sha256")
	clear, ok4 := p.Bool("clear")
	expSHA, ok5 := p.Str("expect_sha256")
	expPos, ok6 := p.Str("expect_position")
	expShow, ok7 := p.Bool("expect_show")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 ||
		pos == nil || show == nil || expSHA == nil || expPos == nil || expShow == nil || normaliseLogoAlign(*pos) != *pos {
		return want, expect, nil, bad
	}
	want = receiptLogoState{Position: *pos, Show: *show}
	expect = receiptLogoState{SHA256: *expSHA, Position: *expPos, Show: *expShow}
	remove := clear != nil && *clear
	switch {
	case sum != nil && (remove || !cloudsync.ValidImageSHA256(*sum)):
		return want, expect, nil, bad
	case remove && *show:
		return want, expect, nil, bad
	case remove:
		sum = new(string)
	}
	if sum != nil {
		want.SHA256 = *sum
	}
	return want, expect, sum, nil
}

// fetchReceiptLogo downloads and checks the picture. The cloud sends a PNG of
// the designer's own size. It is stored as it is, so its checksum stays the one
// my. knows; anything else is refused.
func fetchReceiptLogo(ctx context.Context, sha string) ([]byte, error) {
	raw, err := cloudsync.FetchImage(ctx, sha)
	if err != nil {
		return nil, err
	}
	img, _, err := imaging.DecodeBoundedFormats(raw, receiptLogoMaxEdge*receiptLogoMaxEdge, map[string]bool{"png": true})
	if err != nil || len(raw) > receiptLogoMaxBytes || max(img.Bounds().Dx(), img.Bounds().Dy()) > receiptLogoMaxEdge || print.RasterLogo(raw) == nil {
		return nil, receiptLogoRefusal(receiptLogoUnreadable, "the logo picture could not be read, or it is too large")
	}
	return raw, nil
}

// storeReceiptLogo writes the picture (nil removes it); undo puts the previous
// file back. The caller holds receiptLogoMu.
func storeReceiptLogo(raw []byte) (undo func(), err error) {
	path := receiptLogoPath()
	old, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	undo = func() {
		var e error
		if readErr != nil {
			e = os.Remove(path)
		} else {
			e = writeReceiptLogo(path, old)
		}
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			logging.L().Errorf("receipt logo: put the previous one back: %v", e)
		}
	}
	if raw == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return undo, nil
	}
	return undo, writeReceiptLogo(path, raw)
}

// writeReceiptLogo replaces the file in one step, so a receipt printed at the
// same moment reads the old logo or the new one.
func writeReceiptLogo(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".receipt-logo-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Chmod(0o644), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
