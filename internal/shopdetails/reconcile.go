package shopdetails

// Reconcile is the rule between this till's shop details and the copy the
// shop's cloud profile holds (my.universaltill.com). It never overwrites:
//   - a field empty on the till and filled in the cloud is taken from the
//     cloud (Prefill);
//   - a field filled on both with different values is a Conflict: the form
//     shows both, says which side is newer, and the manager picks;
//   - equal or cloud-empty fields need nothing.
//
// The till has no inbound channel for the cloud copy yet (the check-in answer
// carries only held/shared_since), so the copy arrives through
// KeyCloudProfile, which the cloud-side card fills; until then Reconcile sees
// an empty copy and the form behaves exactly as before.

import (
	"encoding/json"
	"strings"
	"time"
)

// KeyCloudProfile holds the cloud copy: {"values":{field:value,...,"city":..},
// "updated_at":"RFC 3339"}. Shop-wide, written by cloudsync only.
const KeyCloudProfile = "shop.details.cloud_profile"

// CloudCopy is the parsed KeyCloudProfile.
type CloudCopy struct {
	Values    map[string]string `json:"values"`
	UpdatedAt time.Time         `json:"updated_at"`
	// Rev is the cloud's version of the details (0 when it never sent one).
	Rev int64 `json:"rev,omitempty"`
}

// ParseCloudCopy reads KeyCloudProfile ("" or malformed gives an empty copy).
func ParseCloudCopy(raw string) CloudCopy {
	var c CloudCopy
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &c) != nil || c.Values == nil {
		return CloudCopy{}
	}
	return c
}

// Conflict is one field that differs; CloudNewer is true when the cloud copy
// was updated after the till's last change (both times known), false when the
// till is newer or either time is unknown.
type Conflict struct {
	Field, Till, Cloud string
	CloudNewer         bool
}

// ReconcileResult is what the form shows.
type ReconcileResult struct {
	Prefill   map[string]string // field -> cloud value, for fields empty on the till
	Conflicts []Conflict
}

// Reconcile compares the till's values (field name "city" included) with the
// cloud copy. tillChanged is the till's own last-change time (KeyChangedAt).
func Reconcile(till map[string]string, cloud CloudCopy, tillChanged time.Time) ReconcileResult {
	res := ReconcileResult{Prefill: map[string]string{}}
	cloudNewer := !cloud.UpdatedAt.IsZero() && !tillChanged.IsZero() && cloud.UpdatedAt.After(tillChanged)
	for _, f := range append(append([]string{}, Fields...), "city") {
		c := strings.TrimSpace(cloud.Values[f])
		t := strings.TrimSpace(till[f])
		switch {
		case c == "" || c == t:
		case t == "":
			res.Prefill[f] = c
		default:
			res.Conflicts = append(res.Conflicts, Conflict{Field: f, Till: t, Cloud: c, CloudNewer: cloudNewer})
		}
	}
	return res
}
