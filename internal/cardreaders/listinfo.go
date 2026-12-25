package cardreaders

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Reader find details (ADR-0260, card #8204): the answer of the payment plugin's
// `payment.<key>.readers` hook with {"op":"list"}. Core keeps only the fields
// it shows, never the plugin's other fields (a serial number or an IP address
// must not reach a page or a log), and never a row whose id is not reader-id
// shaped (IsReaderID). Core names no provider (owner ruling 2026-12-16).

const (
	// MaxListRows bounds one list answer (the same cap as one state call).
	MaxListRows = MaxRefsPerCall
	// MaxLabelRunes caps a reader label before it is shown or stored.
	MaxLabelRunes = 80 // the stored name is cut later at a word boundary (foundReaderName)
)

// readerIDRE is the generic shape of a provider's reader id: a short
// lower-case prefix, "_", then 1..64 letters or digits (the shape the card
// reader APIs use). A typed serial with no prefix is not one.
var readerIDRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}_[A-Za-z0-9]{1,64}$`)

// IsReaderID reports whether s looks like a provider's reader id. A typed
// serial such as TESTS710 is not one.
func IsReaderID(s string) bool { return readerIDRE.MatchString(s) }

// ListedReader is one row of a list answer.
type ListedReader struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	DeviceType string `json:"device_type"`
	Status     string `json:"status"`
	Location   string `json:"location"`
	// LiveMode is nil when the plugin did not say.
	LiveMode *bool `json:"livemode,omitempty"`
}

// Online reports whether the reader said it is online.
func (r ListedReader) Online() bool { return r.Status == "online" }

// Offline reports whether the reader said it is offline. A reader that said
// neither (a provider whose terminal list has no such field) is neither
// (ut-docs#8548).
func (r ListedReader) Offline() bool { return r.Status == "offline" }

// ListAnswer is a parsed list answer. Error is "" or one known code.
type ListAnswer struct {
	Readers []ListedReader `json:"readers"`
	Error   string         `json:"error,omitempty"`
}

var knownListErrors = map[string]bool{
	"reader_mode_mismatch": true, "invalid_host_credential": true, "invalid_secret_key": true,
	"key_lacks_terminal_read": true, "no_secret_key": true, "invalid_location": true,
	"network_error": true, "provider_error": true,
}

// providerOwnErrorRE is a plugin's "<provider id>_error" code: its provider's
// own API failed. Shown as the generic provider_error label, whatever the id.
var providerOwnErrorRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}_error$`)

// ParseListAnswer maps a plugin's list answer. A malformed, empty or
// oversize answer is an empty list with no error; an error code outside the
// known set becomes "unknown" (a plugin string is never shown).
func ParseListAnswer(raw json.RawMessage) ListAnswer {
	out := ListAnswer{Readers: []ListedReader{}}
	if len(raw) == 0 || len(raw) > MaxAnswerBytes {
		return out
	}
	var body struct {
		Readers []struct {
			ReaderID   string `json:"reader_id"`
			ID         string `json:"id"`
			Label      string `json:"label"`
			DeviceType string `json:"device_type"`
			Status     string `json:"status"`
			Location   string `json:"location"`
			LiveMode   *bool  `json:"livemode"`
		} `json:"readers"`
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return out
	}
	if body.Error != "" {
		out.Error = "unknown"
		switch {
		case knownListErrors[body.Error]:
			out.Error = body.Error
		case providerOwnErrorRE.MatchString(body.Error):
			out.Error = "provider_error"
		}
	}
	for _, r := range body.Readers {
		if len(out.Readers) >= MaxListRows {
			break
		}
		id := r.ReaderID
		if id == "" {
			id = r.ID
		}
		if !IsReaderID(id) {
			continue
		}
		out.Readers = append(out.Readers, ListedReader{
			ID: id, Label: capRunes(r.Label, MaxLabelRunes), DeviceType: capRunes(r.DeviceType, 32),
			Status: capRunes(r.Status, 16), Location: capRunes(r.Location, 64), LiveMode: r.LiveMode,
		})
	}
	return out
}

func capRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n])
	}
	return s
}
