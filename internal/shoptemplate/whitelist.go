package shoptemplate

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The seed whitelist is derived, not hand-kept: a key is seedable when the
// till settings registry (internal/data) flags it `template_default` (tier
// normal, not secret, not in a denied family) and a value is valid when it
// fits the key's registry type: a bool's on/off spelling (both of them: a shop
// type may default a switch to off as well as on), an enum's options, an int's
// min..max. internal/data registers the rules at start-up (RegisterSeedRules);
// shoptemplate is a leaf and cannot import the registry itself. Nothing is
// seedable until rules are registered (fail closed). A template may pre-set
// only these shop-wide defaults, once, when the shop type is first chosen.
// `theme` is the one per-till seed and is not a registry row.

// SeedRule says which values a seedable key accepts.
type SeedRule struct {
	// Values is the closed set (a bool's on and off spelling, or an enum's options).
	Values []string
	// Int, with Min and Max (inclusive), is an integer key.
	Int      bool
	Min, Max int
	// Pattern, when set, is a regular expression a text value must match.
	Pattern string
	// JSONList, when set, makes the value a JSON array of unique ids that all
	// come from this set (a multi-choice such as the barcode types); never empty.
	JSONList []string
	// Default is the key's code default: the value a shop runs with when the
	// setting was never written. A shop type's explicit value equal to it
	// needs no stored row.
	Default string
}

var (
	seedMu    sync.RWMutex
	seedRules = map[string]SeedRule{}
)

// RegisterSeedRules replaces the set of seedable keys and their value rules.
// Called once by internal/data from the registry (and by tests).
func RegisterSeedRules(rules map[string]SeedRule) {
	seedMu.Lock()
	defer seedMu.Unlock()
	seedRules = make(map[string]SeedRule, len(rules))
	for k, r := range rules {
		seedRules[k] = r
	}
}

// SeedRuleFor returns the rule of a registered seedable key.
func SeedRuleFor(key string) (SeedRule, bool) {
	seedMu.RLock()
	defer seedMu.RUnlock()
	r, ok := seedRules[key]
	return r, ok
}

// SeedKeys lists the registered seedable keys (not `theme`), sorted by the caller.
func SeedKeys() []string {
	seedMu.RLock()
	defer seedMu.RUnlock()
	out := make([]string, 0, len(seedRules))
	for k := range seedRules {
		out = append(out, k)
	}
	return out
}

// perTillSeedKeys are seeded per till, not shop-wide (ADR-0190 amendment 1:
// `theme` is the single exception), and are exempt from the registry `normal`
// tier check because they are not registry rows.
var perTillSeedKeys = map[string]bool{"theme": true}

// seedDenyPrefixes are the families a template can never touch, however the
// whitelist is edited later: money, fiscal, tax, identity and security
// settings. Defence in depth: IsSeedable checks this before the whitelist.
var seedDenyPrefixes = []string{
	"payment.", "payments.", "fiscal.", "tax.", "vat.", "auth.", "staff.", "pin.",
	"permission.", "security.", "cloud.", "registration.", "privacy.", "backup.passphrase", "backup.offsite.", "backup.key",
}

// IsDeniedSeedKey reports whether key is in a family no template may seed.
func IsDeniedSeedKey(key string) bool {
	for _, p := range seedDenyPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// IsSeedable reports whether key is a registered seedable key (or the per-till
// theme) and not in a denied family.
func IsSeedable(key string) bool {
	if IsDeniedSeedKey(key) {
		return false
	}
	if perTillSeedKeys[key] {
		return true
	}
	_, ok := SeedRuleFor(key)
	return ok
}

// IsPerTillSeedKey reports whether a seed for key is stored per till rather
// than shop-wide (only `theme`).
func IsPerTillSeedKey(key string) bool { return perTillSeedKeys[key] }

// SeedValueValid reports whether value is allowed for the seedable key. An
// unknown key is never valid (a newer cloud may know keys this till does not).
func SeedValueValid(key, value string) bool {
	if !IsSeedable(key) {
		return false
	}
	if perTillSeedKeys[key] { // theme: any non-empty name, owned by the theme registry
		return value != ""
	}
	r, _ := SeedRuleFor(key)
	if len(r.JSONList) > 0 {
		var ids []string
		if err := json.Unmarshal([]byte(value), &ids); err != nil || len(ids) == 0 {
			return false
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] || !slices.Contains(r.JSONList, id) {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if r.Pattern != "" {
		re, err := regexp.Compile(r.Pattern)
		return err == nil && re.MatchString(value)
	}
	if r.Int {
		n, err := strconv.Atoi(value)
		return err == nil && strconv.Itoa(n) == value && n >= r.Min && n <= r.Max
	}
	for _, v := range r.Values {
		if v == value {
			return true
		}
	}
	return false
}
