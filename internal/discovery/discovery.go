// Package discovery implements LAN till discovery over mDNS (ADR-0033 part
// 1, universaltill/ut-docs#264 — #183 was closed "completed" with zero code
// and this is the actual implementation).
//
// It has two halves: Advertiser (a primary announces itself on the LAN) and
// Browse (a replica-to-be finds primaries on demand). Both sides need the
// SAME stable identifier for a primary — TillID below is that
// single source of truth, shared with the pairing verification-code flow so
// a replica that learns a primary's id off mDNS and a primary computing its
// own verification code server-side agree on the identical value. The id is
// stable until the till is promoted: promote mints a fresh one, because a
// joined till's copy is its former main till's id (ut-docs#5893).
package discovery

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// TillIDSettingKey is the settings-table key holding this till's LAN
// discovery identity.
const TillIDSettingKey = data.LANDiscoveryTillIDSettingsKey

// SettingsReader is the minimal settings access TillID and ReportedTillID
// need — satisfied by *data.SettingsRepo and by test doubles that don't
// want the real data layer.
type SettingsReader interface {
	Get(ctx context.Context, key string) (string, bool, error)
	GetOrCreate(ctx context.Context, key, defaultValue string) (string, error)
}

// TillID returns this till's LAN-discovery id, generating and persisting a
// fresh uuid the first time it's called (get-or-create) — every caller,
// across the whole process and across restarts, must see the same value
// (promote replaces it in SettingsRepo.ClearReplicaIdentity, ut-docs#5893),
// which is why this is the one function anything needing this id should
// call rather than each generating its own.
//
// Falls back to SettingsRepo.GetOrCreate, not a Get-then-Set of its own,
// once the id doesn't exist yet: on a fresh DB, two concurrent callers doing
// read-then-write can each miss the Get, each generate a different uuid,
// and last-Set-wins — the caller holding the losing uuid then returns an id
// nothing else agrees on (ut-docs#271). GetOrCreate resolves that atomically
// in the data layer so every caller, racing or not, converges on the same
// persisted value. The steady-state case (id already exists, true on every
// call after the first) is checked with a plain Get first — GetOrCreate
// takes a database-wide write lock even when nothing needs writing, and
// this id changes at most once per install, so paying that cost on every
// call (this is polled every 30s by the manager's pending-pairings view)
// would be pure waste; the race this whole function exists to close only
// happens on the absent path anyway.
func TillID(ctx context.Context, settings SettingsReader) (string, error) {
	if v, ok, err := settings.Get(ctx, TillIDSettingKey); err != nil {
		return "", err
	} else if ok {
		return v, nil
	}
	v, err := settings.GetOrCreate(ctx, TillIDSettingKey, uuid.NewString())
	if err != nil {
		return "", err
	}
	return v, nil
}

// syncTillIDSettingKey mirrors enroll's keySyncTillID and cloudsync's inline
// "sync.till_id": the id a joined till was given by its main till's roster.
const syncTillIDSettingKey = "sync.till_id"

// ReportedTillID is the one id a till reports upstream as its own till_id —
// the cloud heartbeat (cloudsync) and both registration bodies (enroll) —
// so the cloud's device row carries a stable machine key (ut-docs#3307):
//
//   - joined: sync.till_id, the id its main till's roster knows it by;
//   - once joined, now promoted back to main/standalone:
//     data.TillIdentityCloudIDSettingsKey, the sync.till_id that
//     data.SettingsRepo.ClearReplicaIdentity kept, so the cloud row's id
//     does not change under it;
//   - never joined: this till's own LAN id (TillID). It is this machine's own
//     identity, so minting it here (get-or-create) is safe.
//
// Every value is trimmed; a blank tier falls through to the next.
func ReportedTillID(ctx context.Context, settings SettingsReader) (string, error) {
	for _, key := range []string{syncTillIDSettingKey, data.TillIdentityCloudIDSettingsKey} {
		v, ok, err := settings.Get(ctx, key)
		if err != nil {
			return "", err
		}
		if v = strings.TrimSpace(v); ok && v != "" {
			return v, nil
		}
	}
	id, err := TillID(ctx, settings)
	return strings.TrimSpace(id), err
}

// RoleCheckFromSettings builds a RoleCheck (see advertiser.go) backed by a
// real *data.SettingsRepo: empty "sync.primary_url" means primary/
// standalone (advertise), non-empty means replica (don't) — the same rule
// as pages.Deps.SyncPrimaryURL. internal/app.Run wires this straight into
// discovery.NewAdvertiser rather than hand-rolling the same settings.Get +
// strings.TrimSpace inline, so the actual production role-check logic has
// its own direct test coverage instead of only Advertiser's tick logic
// being tested against a synthetic injected bool.
func RoleCheckFromSettings(settings *data.SettingsRepo) RoleCheck {
	return func(ctx context.Context) bool {
		v, _, _ := settings.Get(ctx, "sync.primary_url")
		return strings.TrimSpace(v) == ""
	}
}

// FirstBootChecker is the subset of *auth.Service GateOnFirstBoot depends
// on — narrowed to a seam (same pattern as RoleCheck and mdnsServer) so
// tests never need a real *auth.Service backed by the full auth schema.
type FirstBootChecker interface {
	NeedsFirstBoot(ctx context.Context) (bool, error)
}

// GateOnFirstBoot wraps a RoleCheck so a till also withholds mDNS
// advertising until its own first-boot setup is actually complete
// (ut-docs#1263). RoleCheckFromSettings' rule — empty "sync.primary_url"
// means primary — is equally true of a brand-new, never-configured till,
// so without this gate a device wiped or freshly flashed starts
// advertising itself as a join target within seconds of boot, before a
// human has even opened the setup wizard. Being a blank, not-yet-
// configured device is a different state from being a deliberately
// configured standalone primary, and only the latter should be
// discoverable in someone else's "join an existing shop" scan.
//
// Short-circuits without calling firstBoot at all when inner already
// reports not-primary, mirroring Advertiser.tick's own primary/replica
// switch — a replica has nothing to gate.
//
// Fails closed: if the first-boot check itself errors, this reports false
// (withhold) rather than advertising blind on an unknown setup state.
func GateOnFirstBoot(inner RoleCheck, firstBoot FirstBootChecker) RoleCheck {
	return func(ctx context.Context) bool {
		if !inner(ctx) {
			return false
		}
		needsFirstBoot, err := firstBoot.NeedsFirstBoot(ctx)
		if err != nil {
			logging.L().Warnf("lan discovery: first-boot check failed, withholding advertisement: %v", err)
			return false
		}
		return !needsFirstBoot
	}
}

// advertisedName is the name Advertiser broadcasts over mDNS — deliberately
// separate from internal/pages's OWN shopNameOrEmpty (a different
// function that returns "" for an unnamed shop, used by receipts and reports; this package
// can't call it directly — internal/pages imports internal/discovery for
// the discover-primaries API handler, so the reverse import would be a
// cycle), because the discovery list is the one place several *different*
// shops' names are shown side by side to a human choosing between them.
// Before this, every unconfigured till fell back to the identical literal
// "this shop", so two freshly-unboxed shops scanning the same LAN segment
// showed up as visually indistinguishable candidates, with nothing but a
// raw till-id UUID to tell them apart (ut-docs#1295). This package used to
// carry its own duplicate store-name helper for the same reason (see
// docs/code-reviews/2026-08-02-mdns-lan-discovery.md) — folded into this
// function directly rather than kept as a second, now-unreferenced copy
// (independent review, ut-docs#1295).
//
// Once an operator has actually named their shop, that name is broadcast
// verbatim — the suffix below only ever applies to the still-unset
// fallback, so a legitimately-named shop never carries an id fragment it
// didn't ask for.
func advertisedName(ctx context.Context, settings *data.SettingsRepo, tillID string) string {
	if v, ok, _ := settings.Get(ctx, "store.name"); ok && strings.TrimSpace(v) != "" {
		return v
	}
	suffix := tillID
	if len(suffix) > 4 {
		suffix = suffix[len(suffix)-4:]
	}
	return "this shop (" + suffix + ")"
}

// GateOnReplaced wraps a RoleCheck so a till the shop's owner replaced as
// main till (ut-docs#5058, ADR-0117 amendment 2026-10-26) never advertises
// itself again: its local role still says primary, but the new main till
// holds the role, and two adverts would split the shop's tills.
// isReplaced reads the persisted state (enroll.ReplacedState); injected
// so this package needs no enrolment wiring.
func GateOnReplaced(inner RoleCheck, isReplaced func(ctx context.Context) bool) RoleCheck {
	return func(ctx context.Context) bool {
		if !inner(ctx) {
			return false
		}
		return !isReplaced(ctx)
	}
}

// GateOnLANServer wraps a RoleCheck so a till whose LAN server setting is OFF
// publishes nothing (ADR-0228 Decision 2, ut-docs#7327): on Android the
// advertiser follows the bind. lanOn is injected (the marker-and-database
// answer of internal/lanandroid); nil is closed.
func GateOnLANServer(inner RoleCheck, lanOn func() bool) RoleCheck {
	return func(ctx context.Context) bool {
		if lanOn == nil || !lanOn() {
			return false
		}
		return inner(ctx)
	}
}
