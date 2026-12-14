package pages

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0260 (card #8204): the Stripe App connection on the till. A shop that
// installed the Universal Till Stripe App has no secret key on the till. Its
// main (or standalone) till pulls a short-lived access token from the cloud
// (internal/paybroker credential op) and hands it, per call, to the payment
// plugin as host_credential + host_mode. The route earns no money and moves
// no money through us (owner, 2026-12-14): to the plugin it behaves like an
// own key. Everything here is best effort: a sale never waits for more than
// one bounded token call, and a sale without a token fails the way a missing
// key always did (the plugin declines no_secret_key, nothing is charged).

const (
	// stripeMethod is the payment method key of the Stripe plugin.
	stripeMethod = "stripe" // core-neutral:allow ADR-0260 the Stripe App is a Stripe-only connection; one reviewed seam, no other provider is named
	// stripeCredentialSourceSetting is the shop's credential source for
	// Stripe: "app" (Stripe App connection) or anything else (own key).
	stripeCredentialSourceSetting = "payments.stripe.credential_source" // core-neutral:allow ADR-0260 reviewed seam
	credentialSourceApp           = "app"
	// findReadersTimeout bounds one Find readers action (token + list).
	findReadersTimeout = 10 * time.Second
)

// appCredentialSource reports whether this shop's Stripe credential is the
// Stripe App AND this till may hold its token (main or standalone). A
// replica or additional till never does.
func appCredentialSource(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	v, _, _ := d.Settings.Get(ctx, stripeCredentialSourceSetting)
	if strings.TrimSpace(v) != credentialSourceApp {
		return false
	}
	return ownTillRole(ctx, d) == ""
}

// wireCredentialGate tells the broker which tills may ask for a token.
func wireCredentialGate(d *common.Deps) {
	paybroker.SetCredentialGate(func(ctx context.Context) bool {
		return d != nil && d.Settings != nil && ownTillRole(ctx, d) == ""
	})
	// A write of the credential source drops the held token (ADR-0260 s3,
	// ut-docs#8214): the token belongs to the source it was pulled under.
	data.SetSettingWriteHook(stripeCredentialSourceSetting, paybroker.ForgetHostCredential)
}

// appCredentialMode is the mode ("test" or "live") of the shop's Stripe App
// connection, from the held token; ok=false when the shop does not use the
// app or no token is available (never an error to the caller).
func appCredentialMode(ctx context.Context, d *common.Deps) (string, bool) {
	if !appCredentialSource(ctx, d) {
		return "", false
	}
	c, err := paybroker.HostCredential(ctx)
	if err != nil {
		return "", false
	}
	return c.Mode(), true
}

// withHostCredential returns payload (a copy) with host_credential,
// host_mode and host_credential_required added for a Stripe App shop, for
// every plugin call that reaches Stripe: the reader list/state hook, authorize
// and refund (also a split-tender reversal). Any other method, event, till or
// credential source gets payload back unchanged; a phone (Tap to Pay) leg
// never gets one. The copy is made at the last moment so the token is not in
// any map core keeps, journals or audits.
//
// For an app shop with no token available (cloud slow, backoff, refused) it
// returns errHostCredentialUnavailable and the caller must NOT dispatch: the
// plugin would otherwise use an old stored key, possibly of another account
// (ADR-0260 s3/s6: one source, never mixed, never a fallback).
func withHostCredential(ctx context.Context, d *common.Deps, method, suffix string, payload map[string]any) (map[string]any, error) {
	if method != stripeMethod || (suffix != "authorize" && suffix != "readers" && suffix != "refund") {
		return payload, nil
	}
	if kind, _ := payload["reader_kind"].(string); kind == data.CardReaderKindPhone {
		return payload, nil
	}
	if !appCredentialSource(ctx, d) {
		return payload, nil
	}
	c, err := paybroker.HostCredential(ctx)
	if err != nil {
		return nil, errHostCredentialUnavailable
	}
	out := make(map[string]any, len(payload)+3)
	for k, v := range payload {
		out[k] = v
	}
	out["host_credential"] = c.Token()
	out["host_mode"] = c.Mode()
	out["host_credential_required"] = true
	return out, nil
}

// errHostCredentialUnavailable is a decline the till raises itself (same shape
// as a plugin decline) when an app shop has no token: nothing was sent, nothing
// was charged, the cashier sees "the card connection needs attention".
var errHostCredentialUnavailable error = &plugins.HandlerExitError{
	Code:   2,
	Stdout: json.RawMessage(`{"decline_code":"` + declineCodeInvalidHostCred + `"}`),
}

// noteHostCredentialDecline drops the held token when the plugin refused it
// (invalid_host_credential, or invalid_secret_key from a plugin that does not
// tell the two apart, when this shop uses the app), so the next call pulls a
// new one instead of reusing a dead token.
func noteHostCredentialDecline(ctx context.Context, d *common.Deps, code string) {
	switch code {
	case declineCodeInvalidHostCred:
		paybroker.InvalidateHostCredential()
	case declineCodeInvalidSecretKey:
		if appCredentialSource(ctx, d) {
			paybroker.InvalidateHostCredential()
		}
	}
}

// ---- Find readers ----

// readerFind is the outcome of one Find readers action.
type readerFind struct {
	Ran       bool // the plugin answered
	Answer    cardreaders.ListAnswer
	Mode      string // "test", "live" or "" when not known
	Added     *data.CardReader
	AddedNew  bool
	PluginID  string
	MethodKey string
	NoPlugin  bool // the method has no installed plugin with the readers hook
}

// findReaders asks the method's plugin for the account's readers (op list)
// and, for a TEST shop with exactly one online reader, adds it. A live shop
// never gets an automatic add: the owner picks. Never an error to the caller:
// a plugin that does not answer is "nothing found".
func findReaders(ctx context.Context, d *common.Deps, method string, autoAdd bool) readerFind {
	res := readerFind{MethodKey: method, Answer: cardreaders.ListAnswer{Readers: []cardreaders.ListedReader{}}}
	ctx, cancel := context.WithTimeout(ctx, findReadersTimeout)
	defer cancel()
	pluginID := paymentPluginID(ctx, d, method)
	if pluginID == "" {
		res.NoPlugin = true
		return res
	}
	res.PluginID = pluginID
	if ok, err := data.NewPluginRepo(d.Db).HasActiveHook(ctx, pluginID, readersHook(method)); err != nil || !ok {
		res.NoPlugin = err == nil
		return res
	}
	resp, dispatched, err := blockingPaymentEventDispatch(ctx, d, method, "readers", "", map[string]any{"op": "list"})
	if errors.Is(err, errHostCredentialUnavailable) {
		// An app shop with no token: nothing was asked of the plugin.
		res.Ran = true
		res.Answer.Error = declineCodeInvalidHostCred
		return res
	}
	if err != nil || !dispatched {
		return res
	}
	res.Ran = true
	res.Answer = cardreaders.ParseListAnswer(resp)
	if res.Answer.Error == "invalid_host_credential" {
		paybroker.InvalidateHostCredential()
	}
	res.Mode = shopReaderMode(ctx, d, res.Answer)
	if !autoAdd {
		return res
	}
	if c, added, err := autoAddFoundReader(ctx, d, method, pluginID, res.Mode, res.Answer); err != nil {
		logging.L().Warnf("card readers: auto-add of a found reader failed: %v", err)
	} else if c != nil {
		res.Added, res.AddedNew = c, added
		cardreaders.SharedCache().Reset()
	}
	return res
}

// paymentPluginID is the plugin that owns a payment method, "" when none.
func paymentPluginID(ctx context.Context, d *common.Deps, method string) string {
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.EntryKey == method {
			return e.PluginID
		}
	}
	return ""
}

// shopReaderMode is the mode of the shop's connection: the Stripe App
// token's, else (own key) the one every listed reader agrees on, since
// Stripe lists a key's own mode only; "" when neither is known.
func shopReaderMode(ctx context.Context, d *common.Deps, ans cardreaders.ListAnswer) string {
	if m, ok := appCredentialMode(ctx, d); ok {
		return m
	}
	mode := ""
	for _, r := range ans.Readers {
		if r.LiveMode == nil {
			return ""
		}
		m := data.CardReaderModeTest
		if *r.LiveMode {
			m = data.CardReaderModeLive
		}
		if mode != "" && mode != m {
			return ""
		}
		mode = m
	}
	return mode
}

// readerModeOf is the mode a listed reader is in, "" when unknown.
func readerModeOf(r cardreaders.ListedReader) string {
	if r.LiveMode == nil {
		return ""
	}
	if *r.LiveMode {
		return data.CardReaderModeLive
	}
	return data.CardReaderModeTest
}

// autoAddFoundReader adds the one online reader of a TEST shop. It adds
// nothing for a live shop, an unknown mode, an error answer, zero or several
// online readers. Idempotent: the reader already in the registry is returned
// with added=false, never a second row.
func autoAddFoundReader(ctx context.Context, d *common.Deps, method, pluginID, mode string, ans cardreaders.ListAnswer) (*data.CardReader, bool, error) {
	if mode != data.CardReaderModeTest || ans.Error != "" {
		return nil, false, nil
	}
	var online []cardreaders.ListedReader
	for _, r := range ans.Readers {
		if r.Online() {
			online = append(online, r)
		}
	}
	if len(online) != 1 || readerModeOf(online[0]) == data.CardReaderModeLive {
		return nil, false, nil
	}
	return addFoundReader(ctx, d, method, pluginID, mode, online[0])
}

// addFoundReader writes one found reader to the registry: kind cloud,
// transport internet (the network reader), source found, the mode it was
// found in. If the reader is already active it is returned unchanged.
func addFoundReader(ctx context.Context, d *common.Deps, method, pluginID, mode string, r cardreaders.ListedReader) (*data.CardReader, bool, error) {
	repo := data.NewCardReaderRepo(d.Db)
	if ex, err := repo.GetByRef(ctx, method, r.ID); err == nil && ex.RemovedAt == "" {
		return &ex, false, nil
	} else if err != nil && !errors.Is(err, data.ErrCardReaderNotFound) {
		return nil, false, err
	}
	in := data.CardReader{
		Name: foundReaderName(r.Label, r.ID), MethodKey: method, PluginID: pluginID, ReaderRef: r.ID,
		Kind: data.CardReaderKindCloud, Transport: data.CardReaderTransportInternet,
		Source: data.CardReaderSourceFound, Mode: mode,
	}
	c, err := repo.Create(ctx, in)
	if errors.Is(err, data.ErrCardReaderName) {
		in.Name = foundReaderName("", r.ID)
		c, err = repo.Create(ctx, in)
	}
	if err != nil {
		return nil, false, err
	}
	return &c, true, nil
}

// foundReaderName is "Card reader (<label>)" within the 40 character bound;
// without a label it shows the end of the reader id.
func foundReaderName(label, id string) string {
	const prefix, suffix = "Card reader (", ")"
	room := data.MaxCardReaderNameLen - len([]rune(prefix)) - len([]rune(suffix))
	label = strings.TrimSpace(label)
	if label == "" {
		rs := []rune(id)
		if len(rs) > 6 {
			rs = rs[len(rs)-6:]
		}
		label = string(rs)
	}
	if rs := []rune(label); len(rs) > room {
		label = string(rs[:room])
	}
	return prefix + label + suffix
}

// readerModeMismatch reports whether the chosen registry row was found in
// one mode while the shop's Stripe App connection is in the other. No answer
// from the cloud, no app, or a row of unknown mode is "no mismatch": the
// plugin checks again (reader_mode_mismatch) before it creates a payment.
func readerModeMismatch(ctx context.Context, d *common.Deps, method string, c data.CardReader) bool {
	if method != stripeMethod || c.Mode == "" {
		return false
	}
	mode, ok := appCredentialMode(ctx, d)
	return ok && mode != c.Mode
}
