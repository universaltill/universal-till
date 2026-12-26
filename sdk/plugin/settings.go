package plugin

import "encoding/json"

// Plugin settings asks (ADR-0121 S5, ut-docs#4160). A `choice` setting with
// "options_ask": true gets its dropdown entries from the plugin: declare
// `{"event": "ui.settings.options.ask", "action": "settings"}` in the
// manifest's hooks (and the events:receive permission), decode the ask into
// SettingsOptionsRequest and answer with SettingsOptionsAnswer. Contract:
// ut-docs reference/plugin-views.md, "Settings asks".

// SettingsOptionsAskEvent is the event type of the ask.
const SettingsOptionsAskEvent = "ui.settings.options.ask"

// SettingsOptionsRequest is the ask's payload. Values are the form's current
// non-secret settings, unsaved edits included, each exactly as settings_get
// would return it once saved (a switch is "true"/"false", a number, percent
// or amount its canonical integer text); a secret, list or map is never in
// it — read a saved secret with SettingsGet.
type SettingsOptionsRequest struct {
	Key      string            `json:"key"`
	RecordID string            `json:"record_id,omitempty"` // reserved for record-scoped lists (ut-docs#4158); empty today
	Values   map[string]string `json:"values"`
}

// SettingsOption is one entry of the dropdown. Value is what gets saved: 1 to
// 64 bytes of UTF-8, no comma, no control character, no surrounding space.
// Label is plain text, at most 128 bytes (empty shows the value); the till
// escapes it and never translates it.
type SettingsOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// SettingsOptionsAnswer is the answer: at most 32 options with distinct
// values. Any violation makes the till drop the whole answer and tell the
// operator the choices could not be loaded. A nil or empty Options (or
// returning no answer) is an empty list, not an error.
type SettingsOptionsAnswer struct {
	Options []SettingsOption `json:"options"`
}

// MarshalJSON writes a nil Options as [] rather than null.
func (a SettingsOptionsAnswer) MarshalJSON() ([]byte, error) {
	opts := a.Options
	if opts == nil {
		opts = []SettingsOption{}
	}
	return json.Marshal(struct {
		Options []SettingsOption `json:"options"`
	}{opts})
}

// Plugin settings test (ADR-0121 S5, ut-docs#5961). A manifest
// `settings_tests` entry draws a button on the settings page; pressing it
// saves the form first, then asks the plugin through this event. Declare
// `{"event": "ui.settings.test.ask", "action": "settings"}` in the hooks (and
// the events:receive permission), decode the ask into SettingsTestRequest and
// answer with SettingsTestAnswer. Contract: ut-docs reference/plugin-views.md,
// "Settings asks".

// SettingsTestAskEvent is the event type of the ask.
const SettingsTestAskEvent = "ui.settings.test.ask"

// SettingsTestRequest is the ask's payload: only which test was pressed. No
// setting value is in it, secrets included: read what the check needs (the
// saved API key, the endpoint) with SettingsGet.
type SettingsTestRequest struct {
	Test     string `json:"test"`
	RecordID string `json:"record_id,omitempty"` // reserved for record-scoped tests (ut-docs#4158); empty today
}

// SettingsTestAnswer is the answer, at most 4 KiB, decoded strictly (an
// unknown field, trailing data or a missing "ok" makes the till show "Couldn't
// run the test"). OK is the verdict. Message must be a key of the plugin's own
// locale bundle: the till shows its translation next to the button (a key it
// does not own is dropped, the till shows its generic text). Field names a
// visible top-level setting the failure is about; the till marks it and opens
// its tab. The till waits 10 s; returning no answer reads as "couldn't run".
type SettingsTestAnswer struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
	Field   string `json:"field,omitempty"`
}

// Plugin actions (ut-docs#7436, shop-config-v1.md 4.5). A manifest `actions`
// entry is one thing the plugin can do on ONE till when the shop owner starts
// it in my., for example pairing a card reader. Declare
// `{"event": "ui.settings.action.ask", "action": "settings"}` in the hooks (and
// the events:receive permission), decode the ask into SettingsActionRequest and
// answer with SettingsActionAnswer. Each start is asked at most once.

// SettingsActionAskEvent is the event type of the ask.
const SettingsActionAskEvent = "ui.settings.action.ask"

// SettingsActionRequest is the ask's payload: the action's id and exactly the
// input the manifest declares, already checked by the till. No setting value is
// in it: read what the action needs with SettingsGet.
type SettingsActionRequest struct {
	Action string            `json:"action"`
	Input  map[string]string `json:"input"`
}

// SettingsActionAnswer is the answer, at most 4 KiB, decoded strictly: one
// unknown field, trailing data or a missing "ok" refuses it whole. Message must
// be one of the action's declared `messages`. Writes sets at most 4 of the
// plugin's own register-scope, non-secret settings on this till. Reader lists a
// card reader the action just paired. The till waits 10 s.
type SettingsActionAnswer struct {
	OK      bool              `json:"ok"`
	Message string            `json:"message,omitempty"`
	Writes  map[string]string `json:"writes,omitempty"`
	Reader  *ActionReader     `json:"reader,omitempty"`
}

// ActionReader is a paired card reader for the till's reader list. Method is
// the plugin's own payment entry key, which must declare the
// `payment.<method>.readers` hook; Ref is the provider's reader id; Label is the
// name the shop sees (Ref when empty).
type ActionReader struct {
	Method string `json:"method"`
	Ref    string `json:"ref"`
	Label  string `json:"label,omitempty"`
}
