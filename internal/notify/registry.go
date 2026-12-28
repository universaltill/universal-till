package notify

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind is one registered notification kind. Producers name a kind by its
// constant; a free-text kind is refused (ErrUnknownKind) and caught at build
// time by the kind-literal scan (TestKindLiteralScan).
type Kind struct {
	Name          string // "update.available"
	Source        Source
	Severity      Severity // default
	MaxSeverity   Severity // cap; plugins are capped at important
	TitleKey      string   // stem, e.g. "notifications.kind.update_available.title"
	BodyKey       string   // stem; the final key is BodyKey + "." + variant when Variants is non-empty
	Variants      []string // allowed msg_key suffixes; empty = none
	Targets       []string // allowed Targets() keys; [0] is the default; empty = no action button
	Permission    string   // required_permission stored on the row
	Dismissible   bool
	CountsInBadge bool
	Dot           bool // only "cloud.join" may set it (registry test)
	Pinnable      bool
	Supersedes    bool          // a new Key deletes older rows of this kind
	TTL           time.Duration // 0 = no expiry
}

// Kind names.
const (
	KindCloudNotice        = "cloud.notice"
	KindUpdateAvailable    = "update.available"
	KindUpdateReleaseNotes = "update.release_notes"
	// KindTermsNotice: a new version of the Merchant Terms or of the Data
	// Processing Agreement waits to be read by a manager (ADR-0289).
	KindTermsNotice = "terms.notice"
	// KindOptionTaxOldTill: an option has its own tax code and an additional
	// till is too old to know it (ADR-0294).
	KindOptionTaxOldTill = "tax.option_code_old_till"
)

// ViewPermission is the action every role that may open the centre holds.
const ViewPermission = "notifications.view"

var (
	kindsMu sync.RWMutex
	kinds   = map[string]Kind{
		KindCloudNotice: {
			Name: KindCloudNotice, Source: SourceCloudNotice,
			Severity: SevInfo, MaxSeverity: SevCritical,
			Permission: ViewPermission, Dismissible: true, CountsInBadge: true,
		},
		KindUpdateAvailable: {
			Name: KindUpdateAvailable, Source: SourceUpdate,
			Severity: SevInfo, MaxSeverity: SevInfo,
			TitleKey:   "notifications.kind.update_available.title",
			BodyKey:    "notifications.kind.update_available.body",
			Variants:   []string{"can_update", "android", "download", "blocked", "kiosk"},
			Targets:    []string{"settings.update", "help.updates"},
			Permission: "settings", Dismissible: true, CountsInBadge: true, Supersedes: true,
		},
		KindUpdateReleaseNotes: {
			Name: KindUpdateReleaseNotes, Source: SourceUpdate,
			Severity: SevInfo, MaxSeverity: SevInfo,
			TitleKey:   "notifications.kind.update_release_notes.title",
			BodyKey:    "notifications.kind.update_release_notes.body",
			Targets:    []string{"settings.about"},
			Permission: "settings", Dismissible: true, CountsInBadge: true, Supersedes: true,
			TTL: 30 * 24 * time.Hour,
		},
		// Not dismissible: the row goes when a manager has read the notice
		// (ADR-0289). Managers only ("settings"); a cashier sees no row.
		KindTermsNotice: {
			Name: KindTermsNotice, Source: SourceSystem,
			Severity: SevImportant, MaxSeverity: SevImportant,
			TitleKey:   "notifications.kind.terms_notice.title",
			BodyKey:    "notifications.kind.terms_notice.body",
			Targets:    []string{"terms.notice"},
			Permission: "settings", CountsInBadge: true,
		},
		// Not dismissible: the shop charges too little tax on that till until
		// it is updated or removed.
		KindOptionTaxOldTill: {
			Name: KindOptionTaxOldTill, Source: SourceSystem,
			Severity: SevImportant, MaxSeverity: SevImportant,
			TitleKey:   "notifications.kind.option_tax_old_till.title",
			BodyKey:    "notifications.kind.option_tax_old_till.body",
			Targets:    []string{"tills"},
			Permission: "settings", CountsInBadge: true,
		},
	}
)

// Lookup returns a registered kind.
func Lookup(name string) (Kind, bool) {
	kindsMu.RLock()
	defer kindsMu.RUnlock()
	k, ok := kinds[name]
	return k, ok
}

// Kinds returns every registered kind sorted by Name (guards and tests; test
// kinds registered through RegisterForTest are included while registered).
func Kinds() []Kind {
	kindsMu.RLock()
	defer kindsMu.RUnlock()
	out := make([]Kind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Permissions returns the distinct permission actions rows may require plus
// notifications.view, sorted: the actions a Viewer is built from.
func Permissions() []string {
	seen := map[string]bool{ViewPermission: true}
	for _, k := range Kinds() {
		if k.Permission != "" {
			seen[k.Permission] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// RegisterForTest adds a "test." kind and returns the function that removes
// it. Use notifytest.Register from tests; production code never calls this,
// so it is a deadcode-baseline entry (test-only seam, like the store
// channel's test override), added in its own baseline-only PR (ut-docs#3406).
func RegisterForTest(k Kind) (remove func()) {
	if !strings.HasPrefix(k.Name, "test.") {
		panic("notify: RegisterForTest kinds must be named test.*")
	}
	kindsMu.Lock()
	kinds[k.Name] = k
	kindsMu.Unlock()
	return func() {
		kindsMu.Lock()
		delete(kinds, k.Name)
		kindsMu.Unlock()
	}
}

// MessageKeys returns the locale keys of a row (empty for a cloud row).
func MessageKeys(k Kind, variant string) (title, body string) {
	body = k.BodyKey
	if len(k.Variants) > 0 && body != "" && variant != "" {
		body += "." + variant
	}
	return k.TitleKey, body
}

func validKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// paramsJSON validates and encodes a string map (<= MaxParamsBytes).
func paramsJSON(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	for k := range m {
		if k == "" {
			return "", fmt.Errorf("%w: empty param name", ErrBadItem)
		}
	}
	b, err := json.Marshal(m) // sorted keys: stable bytes
	if err != nil {
		return "", fmt.Errorf("%w: params: %v", ErrBadItem, err)
	}
	if len(b) > MaxParamsBytes {
		return "", fmt.Errorf("%w: params are %d bytes, max %d", ErrBadItem, len(b), MaxParamsBytes)
	}
	return string(b), nil
}

// Validate checks an Item against its kind: pure, no I/O.
func Validate(it Item) (Kind, error) {
	k, ok := Lookup(it.Kind)
	if !ok {
		return Kind{}, fmt.Errorf("%w: %q", ErrUnknownKind, it.Kind)
	}
	if k.Source == SourceCloudNotice {
		return k, fmt.Errorf("%w: %s rows are written by the cloud pull only", ErrBadItem, k.Name)
	}
	if !validKey(it.Key) {
		return k, fmt.Errorf("%w: key must be 1..64 bytes of [0-9A-Za-z._:-]", ErrBadItem)
	}
	if it.Variant != "" && !contains(k.Variants, it.Variant) {
		return k, fmt.Errorf("%w: variant %q is not allowed for %s", ErrBadItem, it.Variant, k.Name)
	}
	if _, err := paramsJSON(it.Params); err != nil {
		return k, err
	}
	target := it.Target
	if target == "" && len(k.Targets) > 0 {
		target = k.Targets[0]
	}
	if it.Target != "" && !contains(k.Targets, it.Target) {
		return k, fmt.Errorf("%w: target %q is not allowed for %s", ErrBadItem, it.Target, k.Name)
	}
	if len(it.TargetParams) > 0 {
		t, ok := Targets()[target]
		if !ok || t.ParamPattern == nil {
			return k, fmt.Errorf("%w: target %q takes no params", ErrBadItem, target)
		}
		for _, v := range it.TargetParams {
			if !t.ParamPattern.MatchString(v) {
				return k, fmt.Errorf("%w: target param does not match its pattern", ErrBadItem)
			}
		}
		if _, err := paramsJSON(it.TargetParams); err != nil {
			return k, err
		}
	}
	if it.Severity != "" {
		if it.Severity.rank() < 0 || it.Severity.rank() > k.MaxSeverity.rank() {
			return k, fmt.Errorf("%w: severity %q above the %s cap %q", ErrBadItem, it.Severity, k.Name, k.MaxSeverity)
		}
	}
	if it.Pinned && !k.Pinnable {
		return k, fmt.Errorf("%w: %s cannot be pinned", ErrBadItem, k.Name)
	}
	return k, nil
}
