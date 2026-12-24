package plugins

import (
	"errors"
	"fmt"
	"strings"
)

// ErrTillTooOld refuses a plugin version that needs a newer till (its signed
// manifest's min_pos_version, ut-docs#3288).
var ErrTillTooOld = errors.New("plugin needs a newer version of the till")

// TillTooOldMsgID is the translated message for ErrTillTooOld.
const TillTooOldMsgID = "plugins.install.error.till_too_old"

// placeholderMinTill is the min_pos_version the early plugins and the old
// developer template carry. No till ever had that version, so it means "any".
const placeholderMinTill = "1.0.0"

// refuseOnOlderTill compares m's minimum with the running version. A build that
// is not a plain release ("dev", a nightly, a release candidate) can be ahead of
// every release, so it has no version to compare and is never refused.
func refuseOnOlderTill(m *Manifest, till string) error {
	till = strings.TrimPrefix(strings.TrimSpace(till), "v")
	if m.MinPOSVersion == "" || m.MinPOSVersion == placeholderMinTill || till == "" || strings.Trim(till, "0123456789.") != "" {
		return nil
	}
	if compareVersions(m.MinPOSVersion, till) > 0 {
		return fmt.Errorf("%w: %s %s needs %s, this till is %s", ErrTillTooOld, m.ID, m.Version, m.MinPOSVersion, till)
	}
	return nil
}
