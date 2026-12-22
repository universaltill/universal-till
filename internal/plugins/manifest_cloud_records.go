package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
)

// ADR-0270 §1 (ut-docs#8637): the signed, optional manifest block
// `cloud_records` declares what a first-party plugin may ask core to upload
// to its cloud host. This file is only the declaration: parse, bounds and
// refusals. The host functions, the gate and the upload are separate steps,
// and a declaration alone uploads nothing.

// CloudRecordsPermission is the ★ review-gated permission behind the block.
// Granted only to a first-party release (installGrantsPermission, and the
// gate re-checks at use): the cloud's consumer registry holds first-party
// consumers only (ADR-0270 §2).
const CloudRecordsPermission = "cloud:records"

// MaxCloudRecordsBytes bounds the raw block a manifest may carry.
const MaxCloudRecordsBytes = 16 << 10

// ADR-0270 §1 caps.
const (
	MaxCloudSnapshots      = 8
	MaxCloudCollections    = 8
	MaxCloudSnapshotBytes  = 256 << 10
	MaxCloudRowBytes       = 16 << 10
	MaxCloudCollectionRows = 100000
)

// Cloud snapshot purposes. function: data a cloud feature the shop turned on
// needs to run. held: the shop's own data held in the cloud (ADR-0255 class
// 7, not in force before ADR-0255 is Accepted: nothing uploads it yet).
const (
	CloudPurposeFunction = "function"
	CloudPurposeHeld     = "held"
)

// The values of `personal`. An empty list means no personal data.
const (
	CloudPersonalStaff     = "staff"
	CloudPersonalClient    = "client"
	CloudPersonalClientRef = "client_ref"
)

var cloudItemNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// CloudSnapshotDecl is one declared snapshot. Field order is the order the
// manifest is signed in: keep it identical to ut-cloud's mirror.
type CloudSnapshotDecl struct {
	Name        string   `json:"name"`
	MaxBytes    int      `json:"max_bytes"`
	Purpose     string   `json:"purpose"`
	Personal    []string `json:"personal"`
	RequiresCap string   `json:"requires_cap,omitempty"`
	// RequiresSetting is the key of a bool setting the plugin declares; an
	// upload of a function snapshot starts only while a manager has it on
	// (ADR-0270 section 3 item 2: the shop's own switch for the feature).
	RequiresSetting string `json:"requires_setting,omitempty"`
}

// CloudCollectionDecl is one declared record collection (always ADR-0255
// class 7).
type CloudCollectionDecl struct {
	Collection  string   `json:"collection"`
	MaxRowBytes int      `json:"max_row_bytes"`
	MaxRows     int      `json:"max_rows"`
	Personal    []string `json:"personal"`
}

// CloudRecordsBlock is the parsed `cloud_records` block.
type CloudRecordsBlock struct {
	Snapshots []CloudSnapshotDecl   `json:"snapshots,omitempty"`
	Records   []CloudCollectionDecl `json:"records,omitempty"`
}

// CloudRecordsBlock parses the manifest's cloud_records block. (nil, nil) when the
// manifest declares none. Unknown fields and trailing data are refused.
func (m *Manifest) CloudRecordsBlock() (*CloudRecordsBlock, error) {
	if len(m.CloudRecords) == 0 {
		return nil, nil
	}
	if len(m.CloudRecords) > MaxCloudRecordsBytes {
		return nil, fmt.Errorf("manifest cloud_records block is %d bytes (max %d)", len(m.CloudRecords), MaxCloudRecordsBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(m.CloudRecords))
	dec.DisallowUnknownFields()
	var b CloudRecordsBlock
	if err := dec.Decode(&b); err != nil {
		return nil, fmt.Errorf("manifest cloud_records: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("manifest cloud_records: unexpected data after the block")
	}
	return &b, nil
}

// SnapshotDecl is the declared snapshot called name, if any.
func (b *CloudRecordsBlock) SnapshotDecl(name string) (CloudSnapshotDecl, bool) {
	if b == nil {
		return CloudSnapshotDecl{}, false
	}
	for _, s := range b.Snapshots {
		if s.Name == name {
			return s, true
		}
	}
	return CloudSnapshotDecl{}, false
}

// validateCloudRecords checks the block at install and rollback (ADR-0270
// §1). It refuses a block without the cloud:records permission, so a plugin
// cannot declare an upload it was never reviewed for.
func validateCloudRecords(m *Manifest) error {
	b, err := m.CloudRecordsBlock()
	if err != nil {
		return err
	}
	if b == nil {
		return nil
	}
	if !slices.Contains(m.Permissions, CloudRecordsPermission) {
		return fmt.Errorf("manifest cloud_records needs the %s permission", CloudRecordsPermission)
	}
	if len(b.Snapshots) == 0 && len(b.Records) == 0 {
		return fmt.Errorf("manifest cloud_records declares nothing")
	}
	if len(b.Snapshots) > MaxCloudSnapshots {
		return fmt.Errorf("manifest cloud_records declares %d snapshots (max %d)", len(b.Snapshots), MaxCloudSnapshots)
	}
	if len(b.Records) > MaxCloudCollections {
		return fmt.Errorf("manifest cloud_records declares %d collections (max %d)", len(b.Records), MaxCloudCollections)
	}
	seen := map[string]bool{}
	for _, s := range b.Snapshots {
		if !cloudItemNameRe.MatchString(s.Name) {
			return fmt.Errorf("manifest cloud_records snapshot name %q must match %s", s.Name, cloudItemNameRe)
		}
		if seen[s.Name] {
			return fmt.Errorf("manifest cloud_records snapshot %q is declared twice", s.Name)
		}
		seen[s.Name] = true
		if s.MaxBytes < 1 || s.MaxBytes > MaxCloudSnapshotBytes {
			return fmt.Errorf("manifest cloud_records snapshot %q max_bytes %d must be 1 to %d", s.Name, s.MaxBytes, MaxCloudSnapshotBytes)
		}
		if err := validateCloudPersonal("snapshot "+s.Name, s.Personal); err != nil {
			return err
		}
		switch s.Purpose {
		case CloudPurposeFunction:
			// The cloud's registry fixes the gate; requires_cap is only a
			// statement it checks, but core refuses one it does not know.
			if !knownCloudCapability(s.RequiresCap) {
				return fmt.Errorf("manifest cloud_records snapshot %q requires_cap %q is not a capability this till knows", s.Name, s.RequiresCap)
			}
			if !declaresBoolSetting(m, s.RequiresSetting) {
				return fmt.Errorf("manifest cloud_records snapshot %q requires_setting %q must be a bool setting the manifest declares", s.Name, s.RequiresSetting)
			}
		case CloudPurposeHeld:
			if s.RequiresCap != "" || s.RequiresSetting != "" {
				return fmt.Errorf("manifest cloud_records snapshot %q is held data and names no requires_cap or requires_setting", s.Name)
			}
		default:
			return fmt.Errorf("manifest cloud_records snapshot %q purpose %q must be %s or %s", s.Name, s.Purpose, CloudPurposeFunction, CloudPurposeHeld)
		}
	}
	seen = map[string]bool{}
	for _, c := range b.Records {
		if !cloudItemNameRe.MatchString(c.Collection) {
			return fmt.Errorf("manifest cloud_records collection name %q must match %s", c.Collection, cloudItemNameRe)
		}
		if seen[c.Collection] {
			return fmt.Errorf("manifest cloud_records collection %q is declared twice", c.Collection)
		}
		seen[c.Collection] = true
		if c.MaxRowBytes < 1 || c.MaxRowBytes > MaxCloudRowBytes {
			return fmt.Errorf("manifest cloud_records collection %q max_row_bytes %d must be 1 to %d", c.Collection, c.MaxRowBytes, MaxCloudRowBytes)
		}
		if c.MaxRows < 1 || c.MaxRows > MaxCloudCollectionRows {
			return fmt.Errorf("manifest cloud_records collection %q max_rows %d must be 1 to %d", c.Collection, c.MaxRows, MaxCloudCollectionRows)
		}
		if err := validateCloudPersonal("collection "+c.Collection, c.Personal); err != nil {
			return err
		}
	}
	return nil
}

// validateCloudPersonal: `personal` must be present (an empty list means no
// personal data) and hold only known, unique categories. The declaration
// drives what the shop is told; a field outside it is caught by the
// consumer's schema test (ADR-0270 §1).
func validateCloudPersonal(what string, personal []string) error {
	if personal == nil {
		return fmt.Errorf("manifest cloud_records %s must list personal (an empty list means none)", what)
	}
	seen := map[string]bool{}
	for _, p := range personal {
		switch p {
		case CloudPersonalStaff, CloudPersonalClient, CloudPersonalClientRef:
		default:
			return fmt.Errorf("manifest cloud_records %s personal %q must be %s, %s or %s", what, p,
				CloudPersonalStaff, CloudPersonalClient, CloudPersonalClientRef)
		}
		if seen[p] {
			return fmt.Errorf("manifest cloud_records %s lists personal %q twice", what, p)
		}
		seen[p] = true
	}
	return nil
}

// cloudRecordsCapabilities are the entitlement capabilities a function
// snapshot may name in requires_cap (ADR-0270 §4: the till refuses one it
// does not know). It mirrors ut-cloud subscription.Capability and is kept
// apart from internal/entitlement on purpose: that table also drives the
// subscription page, and a capability only the upload gate reads does not
// belong there yet.
var cloudRecordsCapabilities = []string{"online_booking"}

func knownCloudCapability(c string) bool {
	return slices.Contains(cloudRecordsCapabilities, c)
}

// declaresBoolSetting reports whether the manifest declares a bool setting
// called key.
func declaresBoolSetting(m *Manifest, key string) bool {
	if key == "" {
		return false
	}
	for _, s := range m.Settings {
		if s.Key == key && s.Type == SettingTypeBool {
			return true
		}
	}
	return false
}
