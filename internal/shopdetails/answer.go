package shopdetails

// The cloud's answer to a check-in that carried shop_details (ut-docs#7738,
// till-shop-details-v1 §Answer): what the till keeps of it and how it is read.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Cloud-bookkeeping keys, shop-wide ("shop." family) so a joined till shows
// the main till's line. Written only by cloudsync on the till whose request
// carried shop_details. Deliberately NOT AgentSettings registry entries: they
// are not settings, must not be remote-writable, and a registry entry would
// change docs/till-settings-registry.json and its ut-cloud mirror.
const (
	// KeyCloudState is one of the Cloud* states, or "".
	KeyCloudState = "shop.details.cloud_state"
	// KeyCloudAt (RFC 3339): the cloud's shared_since (stored, held_older) or
	// this till's answer time (unconfirmed).
	KeyCloudAt = "shop.details.cloud_at"
	// KeyCloudReport is the Digest of the shop_details block the answer refers to.
	KeyCloudReport = "shop.details.cloud_report"
)

// Cloud states stored under KeyCloudState.
const (
	CloudStored       = "stored"
	CloudHeldOlder    = "held_older"
	CloudNotCollected = "not_collected"
	CloudWaiting      = "waiting"
	CloudUnconfirmed  = "unconfirmed"
	CloudWithdrawn    = "withdrawn"
)

// Digest fingerprints a shop_details block (json.Marshal sorts map keys; hex
// SHA-256). "" for nil.
func Digest(block map[string]any) string {
	if block == nil {
		return ""
	}
	b, err := json.Marshal(block)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ClassifyAnswer turns the answer's raw data.shop_details into the state and
// time to store for a request whose block had the given sharing. Lenient:
// absent, null, malformed JSON, an unknown value or a missing/unparseable
// shared_since never yields CloudStored or CloudHeldOlder.
func ClassifyAnswer(raw json.RawMessage, sharing string, answeredAt time.Time) (state, at string) {
	unconfirmed := func() (string, string) {
		return CloudUnconfirmed, answeredAt.UTC().Format(time.RFC3339)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return unconfirmed()
	}
	var a struct {
		Held        string `json:"held"`
		SharedSince string `json:"shared_since"`
		Report      string `json:"report"`
		Collecting  *bool  `json:"collecting"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return unconfirmed()
	}
	switch a.Held {
	case "shared", "withdrawn", "none":
	default:
		return unconfirmed()
	}
	if a.Report != "stored" && a.Report != "not_stored" {
		return unconfirmed()
	}
	if sharing == SharingOff {
		if a.Held == "withdrawn" || a.Held == "none" {
			return CloudWithdrawn, ""
		}
		return unconfirmed()
	}
	if sharing != SharingOn {
		return unconfirmed()
	}
	since := ""
	if t, err := time.Parse(time.RFC3339, a.SharedSince); err == nil && a.Held == "shared" {
		since = t.UTC().Format(time.RFC3339)
	}
	switch {
	case a.Report == "stored" && a.Held == "shared" && since != "":
		return CloudStored, since
	case a.Report == "not_stored" && a.Collecting != nil && *a.Collecting:
		return CloudWaiting, ""
	case a.Report == "not_stored" && a.Collecting != nil && !*a.Collecting:
		if a.Held == "shared" {
			if since != "" {
				return CloudHeldOlder, since
			}
			return unconfirmed()
		}
		return CloudNotCollected, ""
	}
	return unconfirmed()
}
