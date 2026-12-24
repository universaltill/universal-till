package pluginsecretapply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/secrets"
)

// Per-till directives (ut-docs reference/contracts/shop-config-v1.md 4.4 and
// 4.5, ut-docs#7436): set_till_plugin_setting writes one register-scope
// setting of THIS till, run_plugin_action asks a plugin to do one declared
// thing here (pair a reader, test the connection). Both are sealed to this
// till's own key and name this till inside the seal, so a blob copied to
// another till never applies. Any till role takes them; the main-till rule of
// set_plugin_secret does not.
//
// Only declared, non-secret values pass, both ways: input is checked against
// the manifest before the ask, and an answer may carry only a declared message
// key and declared register settings. Free text from a plugin never leaves the
// till.

// Directive types and seal info strings.
const (
	SettingDirectiveType = "set_till_plugin_setting"
	ActionDirectiveType  = "run_plugin_action"
	settingInfo          = "universaltill/till-plugin-setting/v1"
	actionInfo           = "universaltill/plugin-action/v1"
)

// Reason codes of the per-till types.
const (
	ReasonExpired           = "expired"
	ReasonActionNotDeclared = "action_not_declared"
	ReasonActionTimeout     = "action_timeout"
	ReasonActionMalformed   = "action_malformed"
	ReasonActionInterrupted = "action_interrupted"
)

// Host message keys of an action's result (my. holds the texts).
const (
	MessageActionTimeout  = "plugin.action.timeout"
	MessageActionFailed   = "plugin.action.failed"
	MessageReaderNotAdded = "plugin.action.reader_not_added"
)

const (
	maxActionAnswerBytes = 4 << 10
	maxActionWrites      = 4
	maxActionsPerTill    = 2
	registerScope        = "register"
	maxReaderFieldBytes  = 128
)

// ActionAskTimeout bounds one ask.
const ActionAskTimeout = 10 * time.Second

// TillDirective is a decoded per-till directive. Name is the setting key or
// the action id.
type TillDirective struct {
	DirectiveID, PluginID, Name, SecretSealed string
}

// PerTill applies the per-till directives.
type PerTill struct {
	Keys *directivekey.Store
	// Settings is this till's REGISTER rows (LocalMeta and Save alike).
	Settings Settings
	StoreID  func() string
	// DeviceID is this till's cloud device id.
	DeviceID func() string
	Now      func() time.Time
	// Manifest is the installed, verified manifest; false = not installed.
	Manifest func(ctx context.Context, pluginID string) (*plugins.Manifest, bool, error)
	// Ask asks exactly this plugin, bounded by the caller's ctx.
	Ask func(ctx context.Context, pluginID, event string, payload any) (raw []byte, answered bool, err error)
	// OwnMessage: key is in the plugin's own locale bundle (a test's answer;
	// an action declares its messages itself).
	OwnMessage func(pluginID, key string) bool
	Notify     ChangeNotifier
}

type settingPlain struct {
	V          int     `json:"v"`
	DeviceID   string  `json:"device_id"`
	Exp        int64   `json:"exp"`
	Op         string  `json:"op"`
	Ver        int64   `json:"ver"`
	BaseVer    *int64  `json:"base_ver"`
	BaseOrigin *string `json:"base_origin"`
	Value      *string `json:"value"`
	// OwnerChecked: the cloud checked the owner and a fresh sign-in; a
	// notify_on_change setting is refused without it (shop-config-v1 4.4).
	OwnerChecked bool `json:"owner_checked"`
}

type actionPlain struct {
	V        int               `json:"v"`
	DeviceID string            `json:"device_id"`
	Exp      int64             `json:"exp"`
	Action   string            `json:"action"`
	Input    map[string]string `json:"input"`
	// OwnerChecked: the cloud checked the shop owner and a fresh sign-in
	// (shop-config-v1 4.5); an owner_only action without it is refused.
	OwnerChecked bool `json:"owner_checked"`
}

// decodeStrict refuses an unknown field and trailing data.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

func (p *PerTill) open(d TillDirective, directiveType, info string, into any) error {
	kid, have := p.Keys.CurrentKID()
	if !have {
		return fail(ReasonNoKeyPair)
	}
	parts := strings.Split(d.SecretSealed, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return fail(ReasonOpenFailed)
	}
	if parts[1] != kid {
		return fail(ReasonKIDMismatch)
	}
	aad := strings.Join([]string{p.StoreID(), d.DirectiveID, directiveType, p.DeviceID(), d.PluginID, d.Name}, "\n")
	raw, err := p.Keys.OpenSealed(d.SecretSealed, info, aad)
	if err != nil || decodeStrict(raw, into) != nil {
		return fail(ReasonOpenFailed)
	}
	return nil
}

// addressed: the sealed text itself names this till and has not expired.
func (p *PerTill) addressed(v int, deviceID string, exp int64) error {
	switch {
	case v != 1:
		return fail(ReasonOpenFailed)
	case deviceID == "" || deviceID != p.DeviceID():
		return fail(ReasonNotAllowed)
	case p.Now().Unix() > exp:
		return fail(ReasonExpired)
	}
	return nil
}

func (p *PerTill) manifest(ctx context.Context, pluginID string) (*plugins.Manifest, error) {
	m, installed, err := p.Manifest(ctx, pluginID)
	switch {
	case errors.Is(err, plugins.ErrManifestUnverified):
		return nil, fail(ReasonNotAllowed)
	case err != nil:
		return nil, retry(ReasonWriteFailed)
	case !installed || m == nil:
		return nil, fail(ReasonPluginNotInstall)
	}
	return m, nil
}

func logRefused(d TillDirective, err error) {
	if err != nil {
		// The reason code only: never a value, an input or the blob.
		logging.L().Warnf("per-till directive %s (%s) refused: %v", d.DirectiveID, d.PluginID, err)
	}
}

// ApplySetting applies one set_till_plugin_setting. Errors are reason codes;
// ErrRetryable leaves the directive pending.
func (p *PerTill) ApplySetting(ctx context.Context, d TillDirective) (ver int64, err error) {
	defer func() { logRefused(d, err) }()
	if d.PluginID == "" || reserved(d.Name) {
		return 0, fail(ReasonNotAllowed)
	}
	var pt settingPlain
	if err := p.open(d, SettingDirectiveType, settingInfo, &pt); err != nil {
		return 0, err
	}
	return p.applySettingPlain(ctx, d, pt)
}

func (p *PerTill) applySettingPlain(ctx context.Context, d TillDirective, pt settingPlain) (int64, error) {
	if err := p.addressed(pt.V, pt.DeviceID, pt.Exp); err != nil {
		return 0, err
	}
	badOrigin := pt.BaseOrigin != nil && *pt.BaseOrigin != originCloud && *pt.BaseOrigin != originTill
	if pt.Ver < 1 || pt.BaseVer == nil || *pt.BaseVer < 0 || badOrigin || (pt.Op != "set" && pt.Op != "clear") || (pt.Op == "set") != (pt.Value != nil) {
		return 0, fail(ReasonOpenFailed)
	}
	value := ""
	if pt.Value != nil {
		value = *pt.Value
	}
	if !printable(value, maxValueBytes) {
		return 0, fail(ReasonOpenFailed)
	}
	m, err := p.manifest(ctx, d.PluginID)
	if err != nil {
		return 0, err
	}
	decls := DeclaredFrom(m)
	if decl, ok := decls.Settings[d.Name]; ok && (!registerWritable(d.Name, decl) || decl.NotifyOnChange && !pt.OwnerChecked) {
		// A money-routing setting of this till (by THIS till's manifest) is
		// written only when the cloud sealed its owner check (round 2 L1).
		return 0, fail(ReasonNotAllowed)
	}
	a := &Applier{Settings: p.Settings, Notify: p.Notify, scope: registerScope,
		Manifest: ManifestFunc(func(context.Context, string) (Declared, error) { return decls, nil })}
	_, err = a.applyOpened(ctx, Directive{DirectiveID: d.DirectiveID, PluginID: d.PluginID, SettingKey: d.Name, Ver: pt.Ver},
		plaintext{V: 2, Kind: KindPlain, Op: pt.Op, Ver: pt.Ver, BaseVer: pt.BaseVer, BaseOrigin: pt.BaseOrigin, Value: value})
	return pt.Ver, err
}

// registerWritable: a register-scope, non-secret setting whose name is
// neither a credential's nor the host's.
func registerWritable(key string, d Decl) bool {
	return d.Scope == registerScope && d.Type != plugins.SettingTypeSecret && !secrets.IsSecretSettingKey(key) && !reserved(key)
}

// Action is a checked action, ready to be asked.
type Action struct {
	PluginID, ID string
	decl         *plugins.ManifestAction // nil for a settings test
	test         string
	input        map[string]string
	decls        Declared
}

// PrepareAction opens and checks one run_plugin_action without asking the
// plugin: everything that can be refused is refused before the plugin runs.
func (p *PerTill) PrepareAction(ctx context.Context, d TillDirective) (a Action, err error) {
	defer func() { logRefused(d, err) }()
	if d.PluginID == "" || d.Name == "" {
		return Action{}, fail(ReasonNotAllowed)
	}
	var pt actionPlain
	if err := p.open(d, ActionDirectiveType, actionInfo, &pt); err != nil {
		return Action{}, err
	}
	return p.prepareActionPlain(ctx, d, pt)
}

func (p *PerTill) prepareActionPlain(ctx context.Context, d TillDirective, pt actionPlain) (Action, error) {
	if err := p.addressed(pt.V, pt.DeviceID, pt.Exp); err != nil {
		return Action{}, err
	}
	if pt.Action != d.Name {
		return Action{}, fail(ReasonOpenFailed)
	}
	m, err := p.manifest(ctx, d.PluginID)
	if err != nil {
		return Action{}, err
	}
	a := Action{PluginID: d.PluginID, ID: d.Name, input: pt.Input, decls: DeclaredFrom(m)}
	if id, isTest := strings.CutPrefix(d.Name, plugins.TestActionPrefix); isTest {
		// The plugin's own "Test connection" button, started from my.
		known := slices.ContainsFunc(m.SettingsTests, func(t plugins.ManifestSettingsTest) bool { return t.ID == id && !t.Record })
		if !known || !m.HasHook(plugins.SettingsTestAskEvent) {
			return Action{}, fail(ReasonActionNotDeclared)
		}
		if len(pt.Input) > 0 {
			return Action{}, fail(ReasonInvalidValue)
		}
		a.test = id
		return a, nil
	}
	if a.decl = m.Action(d.Name); a.decl == nil || !m.HasHook(plugins.SettingsActionAskEvent) {
		return Action{}, fail(ReasonActionNotDeclared)
	}
	if !a.decl.ValidInput(pt.Input) {
		return Action{}, fail(ReasonInvalidValue)
	}
	// An owner_only action moves card payments: it runs only when the cloud
	// sealed that it checked the owner and a fresh sign-in (review H1).
	if a.decl.OwnerOnly && !pt.OwnerChecked {
		return Action{}, fail(ReasonNotAllowed)
	}
	return a, nil
}

// ActionReader is a card reader the plugin just paired: Method is the payment
// method key it belongs to, Ref the provider's reader id.
type ActionReader struct {
	Method string `json:"method"`
	Ref    string `json:"ref"`
	Label  string `json:"label"`
}

// ActionOutcome is what an action's run came to. Reason "" = the plugin
// answered (OK true or false).
type ActionOutcome struct {
	OK         bool
	Reason     string
	MessageKey string
	Writes     []Write
	Reader     *ActionReader
}

func actionFailed(reason, message string) ActionOutcome {
	return ActionOutcome{Reason: reason, MessageKey: message}
}

// DataJSON is the result's data block: ok, the message key and the written
// keys with their versions. Never a value.
func (o ActionOutcome) DataJSON(vers map[string]int64) string {
	type wrote struct {
		Key string `json:"key"`
		Ver int64  `json:"ver"`
	}
	out := struct {
		OK         bool    `json:"ok"`
		MessageKey string  `json:"message_key,omitempty"`
		Writes     []wrote `json:"writes,omitempty"`
	}{OK: o.OK, MessageKey: o.MessageKey}
	keys := make([]string, 0, len(vers))
	for k := range vers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out.Writes = append(out.Writes, wrote{Key: k, Ver: vers[k]})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// RunAction asks the plugin once and checks its answer. It writes nothing:
// the caller stores Writes with the result in one transaction.
func (p *PerTill) RunAction(ctx context.Context, a Action) ActionOutcome {
	event, payload := plugins.SettingsActionAskEvent, any(struct {
		Action string            `json:"action"`
		Input  map[string]string `json:"input"`
	}{a.ID, a.input})
	if a.test != "" {
		event, payload = plugins.SettingsTestAskEvent, struct {
			Test string `json:"test"`
		}{a.test}
	}
	raw, answered, err := p.Ask(ctx, a.PluginID, event, payload)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return actionFailed(ReasonActionTimeout, MessageActionTimeout)
	case err != nil || !answered || len(raw) == 0 || len(raw) > maxActionAnswerBytes:
		return actionFailed(ReasonActionMalformed, MessageActionFailed)
	}
	if a.test != "" {
		return p.testOutcome(a, raw)
	}
	return p.actionOutcome(a, raw)
}

func (p *PerTill) testOutcome(a Action, raw []byte) ActionOutcome {
	var ans struct {
		OK      *bool  `json:"ok"`
		Message string `json:"message"`
		Field   string `json:"field"`
	}
	if decodeStrict(raw, &ans) != nil || ans.OK == nil {
		return actionFailed(ReasonActionMalformed, MessageActionFailed)
	}
	out := ActionOutcome{OK: *ans.OK}
	switch {
	case ans.Message != "" && p.OwnMessage != nil && p.OwnMessage(a.PluginID, ans.Message):
		out.MessageKey = ans.Message
	case !out.OK:
		out.MessageKey = MessageActionFailed
	}
	return out
}

func (p *PerTill) actionOutcome(a Action, raw []byte) ActionOutcome {
	var ans struct {
		OK      *bool             `json:"ok"`
		Message string            `json:"message"`
		Writes  map[string]string `json:"writes"`
		Reader  *ActionReader     `json:"reader"`
	}
	if decodeStrict(raw, &ans) != nil || ans.OK == nil || len(ans.Writes) > maxActionWrites ||
		(ans.Message != "" && !slices.Contains(a.decl.Messages, ans.Message)) {
		return actionFailed(ReasonActionMalformed, MessageActionFailed)
	}
	// A paired reader moves where card payments go: only an owner_only action,
	// which the cloud lets an owner start after a fresh sign-in, may name one
	// (ut-docs#7436, decided 2026-12-24).
	if ans.Reader != nil && (a.decl == nil || !a.decl.OwnerOnly) {
		return actionFailed(ReasonActionMalformed, MessageActionFailed)
	}
	if r := ans.Reader; r != nil && (r.Method == "" || r.Ref == "" || !printable(r.Method, maxReaderFieldBytes) ||
		!printable(r.Ref, maxReaderFieldBytes) || !printable(r.Label, maxReaderFieldBytes)) {
		return actionFailed(ReasonActionMalformed, MessageActionFailed)
	}
	keys := make([]string, 0, len(ans.Writes))
	for k := range ans.Writes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := ActionOutcome{OK: *ans.OK, MessageKey: ans.Message, Reader: ans.Reader}
	for _, k := range keys {
		decl, ok := a.decls.Settings[k]
		if !ok || !registerWritable(k, decl) || !printable(ans.Writes[k], maxValueBytes) {
			return actionFailed(ReasonInvalidValue, MessageActionFailed)
		}
		// A money-routing setting is written only by an owner_only action (review H2).
		if decl.NotifyOnChange && !a.decl.OwnerOnly {
			return actionFailed(ReasonInvalidValue, MessageActionFailed)
		}
		val, err := encode(decl, ans.Writes[k], false)
		if err != nil {
			return actionFailed(ReasonInvalidValue, MessageActionFailed)
		}
		out.Writes = append(out.Writes, Write{Key: k, Scope: registerScope, ValueJSON: val})
	}
	if !out.OK && out.MessageKey == "" {
		out.MessageKey = MessageActionFailed
	}
	return out
}

// NoticeActionPrefix marks an action among a change notice's keys.
const NoticeActionPrefix = "action:"

// NotifyRun tells the notifier about a finished action (ok = it did its job):
// the money-routing settings it wrote, and an owner_only action itself.
func (p *PerTill) NotifyRun(ctx context.Context, a Action, ok bool, changed []string) {
	if p.Notify == nil {
		return
	}
	keys := NotifyKeys(a.decls, changed)
	if ok && a.decl != nil && a.decl.OwnerOnly {
		keys = append(keys, NoticeActionPrefix+a.ID)
	}
	if len(keys) > 0 {
		p.Notify.SettingsChanged(ctx, a.PluginID, keys, originCloud, 0)
	}
}

// Slots bounds the running actions: one per plugin, two per till. Running
// also tells a live run apart from a marker a restart left behind.
type Slots struct {
	mu  sync.Mutex
	run map[string]string // directive id -> plugin id
}

// Take reserves a slot; false = busy, the directive stays pending.
func (s *Slots) Take(directiveID, pluginID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		s.run = map[string]string{}
	}
	if _, dup := s.run[directiveID]; dup || len(s.run) >= maxActionsPerTill {
		return false
	}
	for _, p := range s.run {
		if p == pluginID {
			return false
		}
	}
	s.run[directiveID] = pluginID
	return true
}

// Release frees the slot.
func (s *Slots) Release(directiveID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.run, directiveID)
}

// Running reports whether this process runs the directive now.
func (s *Slots) Running(directiveID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.run[directiveID]
	return ok
}
