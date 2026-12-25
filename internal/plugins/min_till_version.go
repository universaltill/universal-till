package plugins

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrTillTooOld refuses a plugin version that needs a newer till (its signed
// manifest's min_pos_version, ut-docs#3288).
var ErrTillTooOld = errors.New("plugin needs a newer version of the till")

// ErrBadMinTill refuses a manifest whose min_pos_version is not a version.
var ErrBadMinTill = errors.New("plugin manifest min_pos_version is not a version")

// TillTooOldMsgID is the translated message for ErrTillTooOld.
const TillTooOldMsgID = "plugins.install.error.till_too_old"

// BadMinTillMsgID is the translated message for ErrBadMinTill.
const BadMinTillMsgID = "plugins.install.error.bad_min_till"

// badMinTillError carries the value that is not a version.
type badMinTillError struct{ id, version, value string }

func (e *badMinTillError) Error() string {
	return fmt.Sprintf("%v: %s %s has %q", ErrBadMinTill, e.id, e.version, e.value)
}

func (e *badMinTillError) Unwrap() error { return ErrBadMinTill }

// BadMinTillValue returns the min_pos_version err refused, for an operator
// message: at most 40 characters, anything but letters, digits, '.', '-',
// '_', '+' and spaces turned into '?', so it is safe in any page.
func BadMinTillValue(err error) (string, bool) {
	var b *badMinTillError
	if !errors.As(err, &b) {
		return "", false
	}
	out := []rune{}
	for _, r := range b.value {
		if len(out) == 40 {
			break
		}
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".-_+ ", r)) {
			out = append(out, r)
		} else {
			out = append(out, '?')
		}
	}
	return string(out), true
}

// placeholderMinTill is the min_pos_version the early plugins and the old
// developer template carry. No till ever had that version, so it means "any".
var placeholderMinTill = [3]int{1, 0, 0}

// refuseOnOlderTill compares m's minimum with the running version. A minimum
// that is not a version (1 to 3 numbers, an optional "v", spaces trimmed) is
// refused whatever the till. The placeholder in any spelling ("1", "1.0",
// "v1.0.0") means "any". A build that is not a plain release ("dev", a
// nightly, a release candidate) can be ahead of every release, so it has no
// version to compare and is never refused.
func refuseOnOlderTill(m *Manifest, till string) error {
	if strings.TrimSpace(m.MinPOSVersion) == "" {
		return nil
	}
	min, ok := parseTillVersion(m.MinPOSVersion)
	if !ok {
		return &badMinTillError{id: m.ID, version: m.Version, value: m.MinPOSVersion}
	}
	if min == placeholderMinTill {
		return nil
	}
	running, ok := parseTillVersion(till)
	if !ok {
		return nil
	}
	for i := range min {
		if min[i] != running[i] {
			if min[i] > running[i] {
				return fmt.Errorf("%w: %s %s needs %s, this till is %s", ErrTillTooOld, m.ID, m.Version, strings.TrimSpace(m.MinPOSVersion), strings.TrimSpace(till))
			}
			return nil
		}
	}
	return nil
}

// parseTillVersion reads "X", "X.Y" or "X.Y.Z" (optional leading "v", spaces
// trimmed), missing parts 0. Anything else is not a version.
func parseTillVersion(s string) ([3]int, bool) {
	var v [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if s == "" || len(parts) > 3 {
		return v, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 6 || strings.Trim(p, "0123456789") != "" {
			return v, false
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
