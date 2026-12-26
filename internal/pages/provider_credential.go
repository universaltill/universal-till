package pages

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0260 (card #8204), provider framework card 6: a provider's app
// connection on the till. A shop that connected a provider's app has no secret
// key on the till. Its main (or standalone) till pulls a short-lived access
// token from the cloud (internal/paybroker credential op, one slot per
// provider) and hands it, per call, to the payment plugin as host_credential +
// host_mode. Nothing here names a provider: a payment plugin takes part by
// declaring, in its payment entry's config,
//
//	{"connect":{"source_setting":"<own setting>","legacy_source_key":"<core key>"}}
//
// where source_setting holds "app" while the shop uses the connection and
// legacy_source_key (optional) is the core settings key an older release wrote
// the same answer to (also written by the cloud); the plugin setting wins when
// set. Everything is best effort: a sale never waits for more than one bounded
// token call, and a sale without a token fails the way a missing key always
// did (the plugin declines no_secret_key, nothing is charged).

const (
	credentialSourceApp = "app"
	// findReadersTimeout bounds one Find readers action (token + list).
	findReadersTimeout = 10 * time.Second
)

// legacyKeyRe is the shape of a core settings key an entry may declare as its
// legacy credential source.
var legacySourceKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z0-9_]{1,48}){1,4}$`)

// declaredLegacySourceKey is connect.legacy_source_key of an entry's config,
// "" when absent or not a plain settings key that is not secret-looking.
func declaredLegacySourceKey(configJSON string) string {
	var c struct {
		Connect *struct {
			Legacy string `json:"legacy_source_key"`
		} `json:"connect"`
	}
	if json.Unmarshal([]byte(configJSON), &c) != nil || c.Connect == nil ||
		!legacySourceKeyRe.MatchString(c.Connect.Legacy) || plugins.IsSecretSettingKey(c.Connect.Legacy) {
		return ""
	}
	return c.Connect.Legacy
}

// connectEntryOf is the active payment entry of method when it declares a
// connect flow.
func connectEntryOf(ctx context.Context, d *common.Deps, method string) (data.PaymentEntryRow, bool) {
	if d == nil || d.Db == nil || method == "" {
		return data.PaymentEntryRow{}, false
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return data.PaymentEntryRow{}, false
	}
	for _, e := range entries {
		if e.EntryKey == method && declaredSourceSetting(e.ConfigJSON) != "" {
			return e, true
		}
	}
	return data.PaymentEntryRow{}, false
}

// entrySourceIsApp: the plugin's own source setting says "app", else (unset)
// the declared legacy core key does. It also arms the write hook that drops the
// held token when that core key is written (ADR-0260 s3, ut-docs#8214).
func entrySourceIsApp(ctx context.Context, d *common.Deps, e data.PaymentEntryRow) bool {
	v := readConnectSource(ctx, d, e)
	if legacy := declaredLegacySourceKey(e.ConfigJSON); legacy != "" {
		provider := e.EntryKey
		data.SetSettingWriteHook(legacy, func() { paybroker.ForgetHostCredential(provider) })
		if v == "" && d.Settings != nil {
			lv, _, _ := d.Settings.Get(ctx, legacy)
			v = strings.TrimSpace(lv)
		}
	}
	return v == credentialSourceApp
}

// appCredentialSource reports whether this shop's credential for method is the
// provider's app AND this till may hold its token (main or standalone). A
// replica or additional till never does.
func appCredentialSource(ctx context.Context, d *common.Deps, method string) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	e, ok := connectEntryOf(ctx, d, method)
	if !ok || paybroker.IsRelay(method) || !entrySourceIsApp(ctx, d, e) {
		// A relay provider's credential stays in the cloud (card 8548): the
		// till never pulls or hands a token for it.
		return false
	}
	return ownTillRole(ctx, d) == ""
}

// wireCredentialGate tells the broker which tills may ask for a token.
func wireCredentialGate(d *common.Deps) {
	paybroker.SetCredentialGate(func(ctx context.Context) bool {
		return d != nil && d.Settings != nil && ownTillRole(ctx, d) == ""
	})
}

// wireProviderSource tells the broker which provider ids exist: the installed
// payment plugins' entry keys.
func wireProviderSource(d *common.Deps) {
	wireProviderCustody(d)
	paybroker.SetProviderSource(func(provider string) bool {
		if d == nil || d.Db == nil {
			return false
		}
		entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(context.Background())
		if err != nil {
			return false
		}
		for _, e := range entries {
			if e.EntryKey == provider {
				return true
			}
		}
		return false
	})
}

// wireProviderCustody tells the broker which providers keep their credential
// in the cloud (the entry's connect.custody = "relay"), so the till pulls no
// token for them and derives their health from the pairing, and which relay op
// is their refund and where its body names the original payment
// (connect.relay_refund {op, ref}, card 8548).
func wireProviderCustody(d *common.Deps) {
	paybroker.SetCustodySource(func(provider string) string {
		c, _ := entryConnectOf(d, provider)
		return c.Custody
	})
	paybroker.SetRelayRefundSource(func(provider string) (string, string) {
		c, ok := entryConnectOf(d, provider)
		if !ok || c.Custody != "relay" || c.RelayRefund == nil ||
			!relayOpNameRe.MatchString(c.RelayRefund.Op) || !relayRefPtrRe.MatchString(c.RelayRefund.Ref) {
			return "", ""
		}
		return c.RelayRefund.Op, c.RelayRefund.Ref
	})
}

var (
	relayOpNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	relayRefPtrRe = regexp.MustCompile(`^(/[A-Za-z0-9_]{1,64}){1,4}$`)
)

// entryConnect is the part of a payment entry's connect config core reads.
type entryConnect struct {
	Custody     string `json:"custody"`
	RelayRefund *struct {
		Op  string `json:"op"`
		Ref string `json:"ref"`
	} `json:"relay_refund"`
}

// entryConnectOf reads the connect config of provider's active payment entry.
func entryConnectOf(d *common.Deps, provider string) (entryConnect, bool) {
	if d == nil || d.Db == nil {
		return entryConnect{}, false
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(context.Background())
	if err != nil {
		return entryConnect{}, false
	}
	for _, e := range entries {
		if e.EntryKey != provider {
			continue
		}
		var c struct {
			Connect *entryConnect `json:"connect"`
		}
		if json.Unmarshal([]byte(e.ConfigJSON), &c) == nil && c.Connect != nil {
			return *c.Connect, true
		}
		return entryConnect{}, false
	}
	return entryConnect{}, false
}

// appCredentialMode is the mode ("test" or "live") of the shop's connection
// for method, from the held token; ok=false when the shop does not use the app
// or no token is available (never an error to the caller).
func appCredentialMode(ctx context.Context, d *common.Deps, method string) (string, bool) {
	if !appCredentialSource(ctx, d, method) {
		return "", false
	}
	c, err := paybroker.HostCredential(ctx, method)
	if err != nil {
		return "", false
	}
	return c.Mode(), true
}

// withHostCredential returns payload (a copy) with host_credential,
// host_mode and host_credential_required added for an app-connected shop, for
// every plugin call that reaches the provider: the reader list/state hook,
// authorize and refund (also a split-tender reversal). Any other method (one
// that declares no connect flow), event, till or credential source gets
// payload back unchanged; a phone (Tap to Pay) leg never gets one. The copy is
// made at the last moment so the token is not in any map core keeps, journals
// or audits.
//
// For an app shop with no token available (cloud slow, backoff, refused) it
// returns errHostCredentialUnavailable and the caller must NOT dispatch: the
// plugin would otherwise use an old stored key, possibly of another account
// (ADR-0260 s3/s6: one source, never mixed, never a fallback).
func withHostCredential(ctx context.Context, d *common.Deps, method, suffix string, payload map[string]any) (map[string]any, error) {
	switch suffix {
	case "authorize", "readers", "refund", "status":
	default:
		return payload, nil
	}
	if kind, _ := payload["reader_kind"].(string); kind == data.CardReaderKindPhone {
		return payload, nil
	}
	if !appCredentialSource(ctx, d, method) {
		return payload, nil
	}
	c, err := paybroker.HostCredential(ctx, method)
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

// noteHostCredentialDecline drops method's held token when the plugin refused
// it (invalid_host_credential, or invalid_secret_key from a plugin that does
// not tell the two apart, when this shop uses the app), so the next call pulls
// a new one instead of reusing a dead token.
func noteHostCredentialDecline(ctx context.Context, d *common.Deps, method, code string) {
	switch code {
	case declineCodeInvalidHostCred:
		paybroker.InvalidateHostCredential(method)
	case declineCodeInvalidSecretKey:
		if appCredentialSource(ctx, d, method) {
			paybroker.InvalidateHostCredential(method)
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
		paybroker.InvalidateHostCredential(method)
	}
	res.Mode = shopReaderMode(ctx, d, method, res.Answer)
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

// shopReaderMode is the mode of the shop's connection: the app token's, else
// (own key) the one every listed reader agrees on, since a key lists its own
// mode only; "" when neither is known.
func shopReaderMode(ctx context.Context, d *common.Deps, method string, ans cardreaders.ListAnswer) string {
	if m, ok := appCredentialMode(ctx, d, method); ok {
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

// foundReaderName is the reader's own label. A label longer than the 40
// character bound is cut at the last word boundary with an ellipsis; without
// a label it is "Card reader <end of the id>".
func foundReaderName(label, id string) string {
	label = strings.Join(strings.Fields(label), " ")
	if label == "" {
		rs := []rune(id)
		if len(rs) > 6 {
			rs = rs[len(rs)-6:]
		}
		return "Card reader " + string(rs)
	}
	rs := []rune(label)
	if len(rs) <= data.MaxCardReaderNameLen {
		return label
	}
	cut := rs[:data.MaxCardReaderNameLen-1]
	if i := strings.LastIndex(string(cut), " "); i > 0 && rs[len(cut)] != ' ' {
		return string(cut)[:i] + "…"
	}
	return strings.TrimRight(string(cut), " ") + "…"
}

// readerModeMismatch reports whether the chosen registry row was found in
// one mode while the shop's app connection is in the other. No answer
// from the cloud, no app, or a row of unknown mode is "no mismatch": the
// plugin checks again (reader_mode_mismatch) before it creates a payment.
func readerModeMismatch(ctx context.Context, d *common.Deps, method string, c data.CardReader) bool {
	if c.Mode == "" {
		return false
	}
	mode, ok := appCredentialMode(ctx, d, method)
	return ok && mode != c.Mode
}

// bootWireProviderSource is what Init calls; tests that boot the whole app
// replace it so a closed test database does not leak into the next test.
var bootWireProviderSource = wireProviderSource
