// Package handover holds the pure rules of a main-till handover on the till
// (ADR-0234, ut-docs#7374): what a till does when the cloud's designation of
// the shop's main till moves, how a follower and the new main prove to each
// other that both belong to the shop, and how the cloud's wire block is
// validated. No I/O here; the HTTP and database work is in internal/pages and
// internal/data.
package handover

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strconv"
	"strings"
)

// maxDeviceIDLen mirrors the cloud's device id bound.
const maxDeviceIDLen = 200

// SettingEnabled is the per-till switch of the one-step handover behaviour
// (ADR-0234 section 11). Default off; only the owner switches it.
const SettingEnabled = "tills.main_handover_enabled"

// SettingFollowedDevice records the device id of the main till this till last
// followed (per till, "sync." prefix: admin sync never copies it).
const SettingFollowedDevice = "sync.followed_main_device_id"

// WireMainTill is the cloud's vouching block in a check-in answer (ADR-0234
// section 5): the designated main's device id and its LAN address.
type WireMainTill struct {
	DeviceID   string `json:"device_id"`
	LANAddress string `json:"lan_address"`
}

// Designation is a validated WireMainTill plus the link_version it came with.
type Designation struct {
	MainDeviceID string
	LANAddress   string // "" when the cloud has no fresh address
	LinkVersion  int64
}

// ParseWire validates the block. An unusable block (blank or malformed id, an
// address that is not a plain IPv4 ip:port) is not a designation at all: the
// cloud is never trusted to steer a till. A blank address is allowed (the
// till then waits for it).
func ParseWire(w WireMainTill, linkVersion int64) (Designation, bool) {
	id := strings.TrimSpace(w.DeviceID)
	if id == "" || len(id) > maxDeviceIDLen || strings.ContainsAny(id, "\r\n") {
		return Designation{}, false
	}
	addr := strings.TrimSpace(w.LANAddress)
	if addr != "" {
		norm, ok := NormaliseAddr(addr)
		if !ok {
			return Designation{}, false
		}
		addr = norm
	}
	return Designation{MainDeviceID: id, LANAddress: addr, LinkVersion: linkVersion}, true
}

// NormaliseAddr returns "a.b.c.d:port" for a plain IPv4 ip:port, or false. No
// hostnames (a name would add a DNS lookup the proof's host binding does not
// cover). Loopback is allowed: harmless and what tests listen on.
func NormaliseAddr(s string) (string, bool) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(s))
	if err != nil {
		return "", false
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	return net.JoinHostPort(ip.To4().String(), strconv.Itoa(port)), true
}

// Self is what the till knows about itself.
type Self struct {
	Enabled          bool   // tills.main_handover_enabled
	DeviceID         string // its cloud device id
	IsMain           bool   // no sync.primary_url
	PrimaryAddr      string // host:port of its current main ("" for a main)
	FollowedDeviceID string // SettingFollowedDevice
}

// Action is what a till does about a designation.
type Action int

const (
	// ActionNone: nothing to do.
	ActionNone Action = iota
	// ActionBecomeMain: the cloud designates this replica; it promotes in place.
	ActionBecomeMain
	// ActionDemote: this main is no longer the designated one; it becomes a
	// replica of the new main in place (no snapshot, nothing deleted).
	ActionDemote
	// ActionFollow: an additional till or satellite re-points to the new main.
	ActionFollow
	// ActionWait: a move is known but the new main's address is not; the till
	// keeps selling and asks again.
	ActionWait
)

func (a Action) String() string {
	return [...]string{"none", "become_main", "demote", "follow", "wait"}[a]
}

// Decide is the whole rule. It never acts without the switch, a designation
// and an own device id.
func Decide(self Self, d Designation) Action {
	if !self.Enabled || d.MainDeviceID == "" || self.DeviceID == "" {
		return ActionNone
	}
	if d.MainDeviceID == self.DeviceID {
		if self.IsMain {
			return ActionNone
		}
		return ActionBecomeMain
	}
	if !self.IsMain {
		if self.FollowedDeviceID == d.MainDeviceID {
			return ActionNone
		}
		if d.LANAddress != "" && d.LANAddress == self.PrimaryAddr {
			return ActionNone
		}
	}
	if d.LANAddress == "" {
		return ActionWait
	}
	if self.IsMain {
		return ActionDemote
	}
	return ActionFollow
}

const (
	followerLabel = "ut-follow-v1/follower"
	mainLabel     = "ut-follow-v1/main"
)

func mac(key []byte, label string, parts ...string) string {
	if len(key) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, key)
	for _, p := range append([]string{label}, parts...) {
		m.Write([]byte(p))
		m.Write([]byte{'\n'})
	}
	return hex.EncodeToString(m.Sum(nil))
}

func verify(key []byte, got, want string) bool {
	if len(key) == 0 || got == "" || want == "" {
		return false
	}
	g, err1 := hex.DecodeString(got)
	w, err2 := hex.DecodeString(want)
	return err1 == nil && err2 == nil && hmac.Equal(g, w)
}

// FollowerProof is the follower's proof that it holds the shop's key: an HMAC
// over its till id, the main's one-time nonce, its own nonce and the address
// it dialled. The key never leaves either till; a nonce makes it single-use.
func FollowerProof(key []byte, tillID, mainNonce, followerNonce, hostPort string) string {
	return mac(key, followerLabel, tillID, mainNonce, followerNonce, hostPort)
}

// VerifyFollower checks a FollowerProof in constant time.
func VerifyFollower(key []byte, got, tillID, mainNonce, followerNonce, hostPort string) bool {
	return verify(key, got, FollowerProof(key, tillID, mainNonce, followerNonce, hostPort))
}

// MainProof is the new main's answer to the same exchange, under a different
// label, so a follower cannot be tricked into signing a main's proof.
func MainProof(key []byte, tillID, mainNonce, followerNonce, hostPort string) string {
	return mac(key, mainLabel, tillID, mainNonce, followerNonce, hostPort)
}

// VerifyMain checks a MainProof in constant time.
func VerifyMain(key []byte, got, tillID, mainNonce, followerNonce, hostPort string) bool {
	return verify(key, got, MainProof(key, tillID, mainNonce, followerNonce, hostPort))
}
