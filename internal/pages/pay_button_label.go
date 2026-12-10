package pages

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8075 (ADR-0198 / ADR-0235 amendments): the text of a payment
// entry's Pay-grid / Split button. A plugin entry may declare config.button
// (plugins.ButtonConfig): a label per build surface and the key of a text
// setting holding a manager-set "Button name". Only the button text changes;
// payment_methods.name, receipts, reports and payments.method_id keep the
// method's fixed name. Offline, local reads only; any failure shows the
// default label and never blocks the sale screen.

// maxPayButtonNameRunes is the host's own hard cap, independent of the
// manifest's max_len.
const maxPayButtonNameRunes = 24

// payButtonLabel is one method's button: Key the (translatable) default
// label key of the active surface, Text the validated manager override ("" =
// show T(Key)).
type payButtonLabel struct {
	Key  string
	Text string
}

// payButtonSurface picks the label variant: the on-reader app, else iOS,
// else the base entry. goos is runtime.GOOS (a parameter for tests).
func payButtonSurface(goos string) string {
	if buildinfo.OnReaderApp() {
		return plugins.ButtonSurfaceReader
	}
	if goos == "ios" {
		return plugins.ButtonSurfaceIOS
	}
	return plugins.ButtonSurfaceBase
}

// validPayButtonName trims s and reports whether it is a showable button
// name: non-empty, valid UTF-8, one line (no control rune), at most
// maxPayButtonNameRunes runes.
func validPayButtonName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxPayButtonNameRunes {
		return "", false
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return "", false
	}
	return s, true
}

// payButtonLabels maps a payment method id to its button label for the
// methods whose plugin entry declares config.button; other methods get no
// entry (the template falls back to T .Name).
func payButtonLabels(ctx context.Context, d *common.Deps, methods []data.PaymentMethod, goos string) map[string]*payButtonLabel {
	out := map[string]*payButtonLabel{}
	if d == nil || d.Db == nil || len(methods) == 0 {
		return out
	}
	repo := data.NewPluginRepo(d.Db)
	entries, err := repo.ListPaymentEntries(ctx)
	if err != nil {
		logging.L().Debugf("pay button labels: list entries: %v", err)
		return out
	}
	surface := payButtonSurface(goos)
	byKey := make(map[string]data.PaymentEntryRow, len(entries))
	for _, e := range entries {
		byKey[e.EntryKey] = e
	}
	for _, m := range methods {
		e, ok := byKey[m.ID]
		if !ok {
			continue
		}
		cfg, ok := plugins.ParseButtonConfig(e.ConfigJSON)
		if !ok {
			continue
		}
		key, setting := cfg.For(surface, e.Label)
		if surface == plugins.ButtonSurfaceIOS && plugins.IsTapEntryConfig(e.ConfigJSON) {
			// ADR-0198 legal condition: on an iPhone build the tap button
			// keeps Apple's name, whatever the manifest declares.
			setting = ""
		}
		l := &payButtonLabel{Key: key}
		if setting != "" {
			l.Text = storedPayButtonName(ctx, repo, e.PluginID, setting)
		}
		out[m.ID] = l
	}
	return out
}

// storedPayButtonName reads the override; "" on a miss, a read error or an
// invalid stored value (e.g. one pushed from the cloud).
func storedPayButtonName(ctx context.Context, repo *data.PluginRepo, pluginID, setting string) string {
	raw, found, err := repo.GetPluginSetting(ctx, pluginID, setting)
	if err != nil {
		logging.L().Debugf("pay button labels: read setting: %v", err)
		return ""
	}
	if !found {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) != nil {
		return ""
	}
	name, _ := validPayButtonName(s)
	return name
}
