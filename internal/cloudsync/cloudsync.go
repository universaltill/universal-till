// Package cloudsync is the till side of ADR-0018: the shop's till talks to
// Universal Till Cloud on a periodic loop — pushes fleet state (heartbeat +
// health) up, pulls remote-management directives down, applies them through
// the SAME code paths a local operator action would take, and reports each
// result. Best-effort and entirely off the sale path (ADR-0003): a dead
// network just means the next tick retries; checkout never waits on it.
package cloudsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/handover"
	"github.com/universaltill/universal-till/internal/iconid"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/reportlib"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

var (
	// httpClient is shared by every /v1/stores/* call this package makes:
	// post() and postJSON() (diagnostics.go) both use it, plus the two
	// direct httpClient.Do call sites in issue_reports.go. Its Transport is
	// a DEDICATED clone of http.DefaultTransport (ut-docs#2588), not the
	// default transport itself — see newHTTPTransport's own doc comment for
	// why the default's pooling knobs were the wrong fit here.
	httpClient = netaccess.NewClientWithTransport(30*time.Second, newHTTPTransport())
	started    = time.Now()
	// tickIntervalNS/firstDelayNS back the two interval knobs below.
	// atomic.Int64 (nanoseconds), not plain vars: Start()'s loop reads them
	// on every iteration from its own background goroutine, and tests
	// override them to run the loop fast — a plain var would race the
	// goroutine's read against a test's write with no synchronization.
	tickIntervalNS atomic.Int64
	firstDelayNS   atomic.Int64
)

func init() {
	// A till that was off picks up queued directives (e.g. a portal-side
	// "install to tills") right after boot, and a running till within a
	// couple of minutes — each tick is one tiny POST, so the short interval
	// is cheap (Farshid, 2026-07-19). A push channel could replace the poll
	// later; the poll stays as the NAT-safe fallback.
	tickIntervalNS.Store(int64(2 * time.Minute))
	firstDelayNS.Store(int64(15 * time.Second))
	// UT_TEST_CLOUDSYNC_TICK_MS (e2e harness only -- never set on a real
	// till, like UT_TEST_I18N_OVERLAY_DIR): a throwaway till that talks to a
	// fake cloud checks in every N ms (200 minimum) so a spec can watch a
	// notice arrive without waiting two minutes (ut-docs#5366).
	if ms, err := strconv.Atoi(os.Getenv("UT_TEST_CLOUDSYNC_TICK_MS")); err == nil && ms >= 200 {
		tickIntervalNS.Store(int64(ms) * int64(time.Millisecond))
		firstDelayNS.Store(int64(ms) * int64(time.Millisecond))
	}
}

func tickInterval() time.Duration { return time.Duration(tickIntervalNS.Load()) }
func firstDelay() time.Duration   { return time.Duration(firstDelayNS.Load()) }

// newHTTPTransport builds cloudsync's dedicated transport (ut-docs#2588). A
// jittered normal tick ranges up to tickInterval()*1.2 — 144s in
// production — which already exceeds http.DefaultTransport's 90s
// IdleConnTimeout, so sharing that transport meant every routine tick
// reopened a fresh connection (and, against an https cloud endpoint, a
// fresh TLS handshake) instead of reusing the one pooled from the tick
// before. Cloned from DefaultTransport (not built from scratch) to keep its
// proxy-from-env, dial timeouts, TLS handshake timeout and
// ForceAttemptHTTP2 — only the idle-pool knobs below change.
// MaxIdleConns/MaxIdleConnsPerHost stay small: this is one till talking to
// one cloud host, never a fan-out client.
// Reuse ACROSS ticks also needs the server side to keep the connection idle
// that long; ingress-nginx's 75s default keep-alive closes it first, which
// is tracked as ut-docs#2607. Reuse within a tick (sync,
// snapshot, results, issue reports) works regardless.
func newHTTPTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.IdleConnTimeout = 5 * time.Minute // > the slowest jittered normal tick (144s), with headroom
	t.MaxIdleConns = 4
	t.MaxIdleConnsPerHost = 2
	return t
}

// Hooks are the till-local actions a directive may trigger. Each returns a
// short human message for the cloud's result column. A nil hook marks the
// directive type unsupported on this till.
type Hooks struct {
	// ShopSetup holds the handlers of the shop setup directives
	// (shop_setup_directives.go), by directive type.
	ShopSetup map[string]ShopSetupHook
	// CheckinStarted runs before a check-in asks the cloud; the func it returns
	// runs after every directive of that answer was handled, and not when the
	// check-in failed.
	CheckinStarted func(ctx context.Context) (handled func())
	SetSetting     func(ctx context.Context, key, value string) (string, error)
	// SetTillSetting handles the "set_till_setting" directive (ut-docs#2289;
	// Decision 1 of the shared portal-till configuration design in
	// universaltill/ut-docs#2306 — proposed as ADR-0095, PR not yet merged):
	// the same {key, value} shape as set_setting, but the hook itself
	// (pages.cloudSetTillSetting) refuses any key outside an explicit
	// whitelist of safe, non-device-bound shop-config keys — the
	// till-side half of a check the portal also makes, so a stale or buggy
	// portal can never push a printer address, a TSE credential, a PIN or a
	// network setting through. Deliberately a separate hook from SetSetting:
	// that one stays the generic, unrestricted channel and is untouched.
	//
	// expect (ut-docs#5349) is the optional compare-and-set: the value the
	// proposer saw, in the till's stored spelling; nil = the field was
	// absent (an older cloud: unconditional write, as before), a pointer to
	// "" = the proposer saw it unset. A till older than the release that
	// added it ignores the field and writes unconditionally, so the cloud
	// must not rely on it below the registry's RegistryMinTillVersion.
	SetTillSetting func(ctx context.Context, key, value string, expect *string) (string, error)
	// SetTillSettingCond is SetTillSetting plus the per-field version
	// fields of the shop-config design (design-B 4.2): when non-nil it is
	// used instead of SetTillSetting for every set_till_setting directive.
	// A conflict, a stale version or a tier mismatch comes back as a
	// *ReasonError (key conflict | stale_version | tier_mismatch), nothing
	// written. An older cloud sends none of the fields: the zero
	// TillSettingCond means today's unconditional write.
	SetTillSettingCond func(ctx context.Context, key, value string, expect *string, cond TillSettingCond) (string, error)
	// ReportPlugins installs the report plugins the report feed asks for
	// (ADR-0280 §3.3) through the normal marketplace install; nil = none.
	ReportPlugins reportlib.PluginHost
	InstallPlugin func(ctx context.Context, listingID string) (string, error)
	RemovePlugin  func(ctx context.Context, pluginID string) (string, error)
	SetPrice      func(ctx context.Context, itemID string, priceMinor int64) (string, error)
	// AdjustStock handles "adjust_stock" {item_id, qty_delta, reason,
	// location_id?, variant_id?}; variantID/locationID are "" when absent
	// (an older cloud) — the till then picks the location as before
	// (ut-docs#3643), but an item with an active variant needs a variant
	// (ADR-0043); the hook's refusal strings are listed on the till's
	// implementation (pages.cloudAdjustStock).
	AdjustStock func(ctx context.Context, itemID, variantID, locationID string, delta float64, reason string) (string, error)
	// ReceiveStock handles "adjust_stock" with type "receive" (ut-docs#4795):
	// goods in at a location with an optional unit cost (minor units), booked
	// like the till's own POST /api/inventory/receipt. nil on a till without
	// it, which then refuses the directive instead of booking an adjustment.
	ReceiveStock func(ctx context.Context, req ReceiveStockRequest) (string, error)
	// CountStock handles "adjust_stock" with mode "count" (ADR-0168 §4,
	// ut-docs#4749): set the item to the counted quantity while keeping
	// every movement recorded since the count. nil on a till without the
	// mode, which then refuses the directive.
	CountStock func(ctx context.Context, req CountStockRequest) (string, error)
	// ImportCustomers handles "import_customers" (ADR-0168 §5): the hook
	// opens the sealed rows, applies them and returns counts and per-row
	// outcomes. nil on a till without it, which then fails the directive.
	ImportCustomers func(ctx context.Context, d ImportCustomersDirective) (ImportCustomersResult, error)
	// SaveCustomer and EraseCustomer handle "save_customer" and
	// "erase_customer" (ADR-0276): a change request from my. for a customer
	// the shop holds in the cloud. Main till only; nil on a till without
	// them, which then fails the directive.
	SaveCustomer  func(ctx context.Context, d SaveCustomerDirective) (CustomerChangeResult, error)
	EraseCustomer func(ctx context.Context, d EraseCustomerDirective) (CustomerChangeResult, error)
	// SavePromotion and DeletePromotion handle "save_promotion" and
	// "delete_promotion" (ADR-0276): a change request from my. for a
	// promotion a paid shop holds in the cloud. Main till only; delete
	// deactivates. nil on a till without them, which then fails the directive.
	SavePromotion   func(ctx context.Context, d PromotionDirective) (string, error)
	DeletePromotion func(ctx context.Context, code string) (string, error)
	// DeliverPluginEvent handles "plugin_event" (ADR-0121 section 9,
	// ut-docs#3162): it asks the one named plugin and returns its answer, the
	// directive's result message. An error's text is the failure code;
	// ErrPluginEventRetry leaves the directive pending.
	DeliverPluginEvent func(ctx context.Context, e PluginEventDirective) (string, error)
	// ApplyChannelOrder handles "channel_order" and "channel_order_update"
	// (ADR-0169 §9, ut-docs#4768): record the channel's order and move stock
	// (pages.cloudApplyChannelOrder). Idempotent on the order's revision.
	ApplyChannelOrder func(ctx context.Context, o ChannelOrderDirective) (string, error)
	RenameItem        func(ctx context.Context, itemID, name string) (string, error)
	DeactivateItem    func(ctx context.Context, itemID string) (string, error)
	CreateItem        func(ctx context.Context, name string, priceMinor int64, barcode string) (string, error)
	AddBarcode        func(ctx context.Context, itemID, barcode string) (string, error)
	// FiscalTSEReady handles the payload-less "fiscal_tse_ready" directive
	// (ADR-0053, ut-docs#802): the cloud finished reseller-provisioning this
	// shop's TSE, so the till must fetch its operational signing credential
	// (a separate, authenticated, single-use endpoint — the credential never
	// rides the directive itself) and store it locally. The hook only acks
	// success once the credential is confirmed stored on disk.
	FiscalTSEReady func(ctx context.Context) (string, error)
	// DiagnosticModeRevoke handles the "diagnostic_mode_revoke" directive
	// (ADR-0092 §1/§4, ut-docs#2169): Universal Till ended this till's
	// diagnostic session. Payload is {session_id} only — no secret material
	// rides the directive (ADR-0053's "signal, not secret" shape). The hook
	// clears the local active flag AND drains the whole on-disk pending
	// queue for that session in one step, so a revoked till doesn't spend
	// N more ticks rediscovering "not active" one 409 at a time.
	DiagnosticModeRevoke func(ctx context.Context, sessionID string) (string, error)
	// UpsertCategory handles the "upsert_category" directive (ut-docs#2323,
	// ADR-0095 Decision 1) — creates a category (empty id) or updates an
	// existing one's name/colour, through the same repo calls the local
	// admin category editor uses. Modifier-group and kitchen-station
	// attachment are deliberately out of scope here (need the read-side
	// StoreSnapshot extension ADR-0095 Decision 2 hasn't shipped yet).
	UpsertCategory func(ctx context.Context, id, name, color string) (string, error)
	// CreateStockLocation, RenameStockLocation and SetStockLocationActive
	// handle "create_stock_location" {name}, "rename_stock_location"
	// {location_id, name} and "set_stock_location_active" {location_id,
	// active} (ut-docs#3383): the stock locations node in my. Main-till only
	// (stock_locations is primary-wins synced, like the catalog), through
	// the same POSRepo calls the till's own /locations admin page makes,
	// audited and idempotent — an existing active location of the same
	// name, a rename to the current name or a location already in the
	// asked-for state applies with no write. Deactivating refuses with the
	// locations page's own wording (locations.error.in_use /
	// last_location), which becomes the directive's failure message. See
	// pages.cloudCreateStockLocation & co.
	CreateStockLocation    func(ctx context.Context, name string) (string, error)
	RenameStockLocation    func(ctx context.Context, id, name string) (string, error)
	SetStockLocationActive func(ctx context.Context, id string, active bool) (string, error)
	// SaveKitchenStation and SetKitchenStationEnabled handle
	// "save_kitchen_station" {id?, name, destination_type} and
	// "set_kitchen_station_enabled" {station_id, enabled}: my.'s kitchen
	// stations node (ADR-0255 Proposed, class 3b). Main-till only
	// (kitchen_stations is primary-wins synced), through the same POSRepo
	// calls the /kitchen-stations page makes, audited and idempotent. The
	// printer address never travels: a station that prints is created
	// disabled until the address is chosen on this till. Stations are only
	// ever soft-disabled. See pages.cloudSaveKitchenStation & co.
	SaveKitchenStation       func(ctx context.Context, id, name, destinationType string) (string, error)
	SetKitchenStationEnabled func(ctx context.Context, id string, enabled bool) (string, error)
	// SetRegisterLocation handles "set_register_location" {register_id,
	// location_id} (ut-docs#3642): which stock location a register takes
	// stock from, from my.'s registers node. locationID "" unassigns. Main-till
	// only (registers are primary-wins synced), through the same
	// POSRepo.SetRegisterLocation the till's /registers page uses, audited
	// (register / register_update) and idempotent — a register already at
	// the asked-for location applies with no write. A non-empty location
	// must exist and be active, unless it is the register's current one.
	// See pages.cloudSetRegisterLocation.
	SetRegisterLocation func(ctx context.Context, registerID, locationID string) (string, error)
	// UpdateCategory handles the "update_category" directive (ut-docs#2354):
	// a partial edit of an EXISTING category from the cloud's category
	// editor, which picks from the categories/groups/stations the till last
	// reported (#2472). A nil argument means "keep"; a non-nil one sets the
	// field (color "" clears it; an empty list clears that link set). A
	// separate type rather than new upsert_category keys so an older till
	// fails it visibly ("unknown directive type") instead of ignoring the
	// links and reading an absent colour as "clear".
	UpdateCategory func(ctx context.Context, id string, name, color *string, groupIDs, stationIDs *[]string) (string, error)
	// UpdateItemDetails handles the "update_item_details" directive
	// (ut-docs#2324, ADR-0095 Decision 1) — a partial update of an existing
	// item's sku/description/unit/colour/is_weighed/stock_untracked, through
	// the same read-modify-write the local admin item editor's
	// catalogtypes.ItemInput round-trip makes. Each *string/*bool pointer is
	// nil when its field is ABSENT from the directive's payload, meaning
	// "leave this field untouched" — not "clear it" or "set false". Only
	// item_id is required; every other field is optional. Category/brand/
	// tax-code assignment is deliberately out of scope here (needs the
	// read-side lookup sync ADR-0095 Decision 2 hasn't shipped yet,
	// ut-docs#2354).
	UpdateItemDetails func(ctx context.Context, itemID string, sku, description, unit, color *string, isWeighed, stockUntracked *bool) (string, error)
	// SetQuickButtonLayout handles the "set_quick_button_layout" directive
	// (ut-docs#2321, order-only slice of ADR-0095's Decision 1 — per-item
	// colour/tab reassignment from the cloud panel is explicit deferred
	// scope, tracked as a follow-up card, not implemented here): reorders
	// the shop's quick-sale (shortcut) buttons from the cloud's layout
	// panel — barcodes arrive as the FULL ordered list, display order
	// first, the same UpdateOrder call the till's own Designer
	// move-up/move-down reorder makes locally. Unlike the LAN route (which
	// trusts its own page to always post the full list), the hook rejects
	// a payload that doesn't cover exactly the till's current button set —
	// a missing or unrecognized barcode is refused, not a silent no-op.
	SetQuickButtonLayout func(ctx context.Context, barcodes []string) (string, error)
	// UpsertModifierGroup handles the "upsert_modifier_group" directive
	// (ut-docs#2322 "modifier groups editor" slice of ut-docs#2289, ADR-0095
	// Decision 1) — creates a NEW modifier group (with zero or more options)
	// through the same repo calls a local admin creator would use. itemID
	// is optional since ADR-0101 (ut-docs#2399): blank creates a shop-wide
	// group with no assignment; present, the group is also linked to that
	// existing till item. CREATE-ONLY, deliberately: there is no group id in
	// this directive's payload at all, the same scope cut UpsertCategory
	// above shipped with — the cloud panel has no way to discover an
	// existing group's id to edit by, or to offer an "attach an existing
	// group" picker, until the read-side StoreSnapshot extension (ADR-0095
	// Decision 2) ships. See pages.cloudUpsertModifierGroup.
	UpsertModifierGroup func(ctx context.Context, itemID, name string, required bool, minSelect, maxSelect int, options []ModifierGroupOption) (string, error)
	// The manage-shop catalog directives (ut-docs
	// reference/manage-shop-catalog-api.md §3). All five are main-till only:
	// Tick skips them on a satellite till (no apply, no result post). Each
	// hook applies its change atomically through the till's own repository
	// write path, writes one audit row and is idempotent. The save types
	// take a patch of pointer fields — nil means the field was absent.
	SaveItem            func(ctx context.Context, p data.ItemPatch) (string, error)
	SaveCategory        func(ctx context.Context, p data.CategorySave) (string, error)
	DeleteCategory      func(ctx context.Context, id, moveItemsTo string) (string, error)
	SaveModifierGroup   func(ctx context.Context, p data.ModifierGroupSave) (string, error)
	DeleteModifierGroup func(ctx context.Context, id string) (string, error)
	// ModifierGroupUnused refuses a group an item or category still offers;
	// asked first when delete_modifier_group carries only_unused (ut-docs#3318).
	ModifierGroupUnused func(ctx context.Context, id string) error
	// DeleteItem handles "delete_item" {id} (ut-docs#3317): the owner
	// deleted an item in my., which offers Delete only while the cloud's
	// copy says the item was never sold. That flag is advisory: the hook
	// re-checks on the till's own data (never sold, not on a quick button,
	// not in an open or parked basket) and refuses with the reason —
	// "sold 14 times — deactivate it instead" — or deletes the item for
	// good through the catalog cleanup's own repository rule. Main-till
	// only; idempotent (an item already gone reports "already deleted").
	DeleteItem func(ctx context.Context, id string) (string, error)
	// SaveOptionSet / DeleteOptionSet handle "save_option_set" /
	// "delete_option_set" (ut-docs#3319): main-till only like the
	// modifier-group pair. Delete refuses a set still applied to an item;
	// the hook's error text names those items and is the directive's
	// failure message.
	SaveOptionSet   func(ctx context.Context, p data.OptionSetSave) (string, error)
	DeleteOptionSet func(ctx context.Context, id string) (string, error)
	// SaveItemVariant handles "save_item_variant" (ut-docs#3477): an
	// item's variant added, edited, deactivated or reactivated from my.
	// Main-till only like the catalog hooks above; one transaction
	// (CatalogRepo.SaveVariant), audited, idempotent. A variant is never
	// deleted — active=false retires it.
	SaveItemVariant func(ctx context.Context, p data.VariantSave) (string, error)
	// ApplyItemOptionSets handles "apply_item_option_sets" (contract §3.13,
	// ut-docs#4163): my. sets which option sets an item's range uses and,
	// with generate, has the till generate the missing variants through
	// the same OptionSetRepo generator its catalog panel uses — so the
	// variants carry their option links and a later Generate on the till
	// never duplicates them. Main-till only; every refusal is checked
	// before anything is written; idempotent.
	ApplyItemOptionSets func(ctx context.Context, p ItemOptionSetsApply) (string, error)
	// SetCategoryOrder handles "set_category_order" (contract §3.8,
	// ut-docs#3075): the owner's category order from my., as the full
	// ordered id list. Main-till only like the five above. The hook
	// refuses an id that is not a categories row (nothing written), then
	// makes the same CatalogRepo.SetCategorySortOrder call the till's own
	// category list and Designer reorders make — unlisted categories keep
	// their relative order after the listed ones. Audited, idempotent.
	SetCategoryOrder func(ctx context.Context, ids []string) (string, error)
	// SetCategoryItemOrder handles "set_category_item_order" (contract
	// §3.14, ut-docs#3105): the owner's order of one category's items from
	// my. Main-till only. apply decodes and validates the payload; the
	// hook refuses an unknown category, an unknown item or one in another
	// category (nothing written), then deals the listed items' sale-screen
	// tiles into the slots the category's tiles already hold -- no other
	// category's tile moves. Audited on a real change, idempotent.
	SetCategoryItemOrder func(ctx context.Context, categoryID string, itemIDs []string) (string, error)
	// ItemTilePositions supplies the snapshot's per-item tile_pos (contract
	// §3.7, ut-docs#3105): item id -> 0-based position of its first
	// sale-screen tile. nil, or an error, leaves tile_pos out of the
	// snapshot; the cloud then keeps the values it had (§3.7).
	ItemTilePositions func(ctx context.Context) (map[string]int, error)
	// SetCatalogImage handles "set_catalog_image" (contract §3.9,
	// ut-docs#3076): an item or category image set or removed in my.
	// Main-till only like the catalog hooks above. apply decodes and
	// validates the payload (rule 1's shape checks); the hook refuses an id
	// that is not on this till, then — for a set — calls img.Fetch (the
	// download from the cloud with the store credential, size-capped and
	// checksum-verified) and writes through the till's own upload path, or
	// — for a clear — the till's own Remove. Audited, idempotent.
	SetCatalogImage func(ctx context.Context, img CatalogImage) (string, error)
	// The till user directives (ut-docs reference/till-user-directives.md
	// §4, ADR-0115 amendment 2026-09-25): main-till only, like the catalog
	// ones above. Each opens pin_sealed (when present) with the main
	// till's directive key and checks/hashes the PIN before its single
	// write transaction, then applies through the same AuthRepo guards as
	// the till's own users screens, audited and idempotent.
	SaveUser       func(ctx context.Context, u UserDirective) (string, error)
	SetUserPIN     func(ctx context.Context, u UserDirective) (string, error)
	DeactivateUser func(ctx context.Context, u UserDirective) (string, error)
	// SetPluginSecret handles "set_plugin_secret" (ADR-0213 Decision 5,
	// ut-docs#6960): main-till only. The hook owns everything about the
	// sealed value (opening it, the allow-list, the write); this package
	// only decodes the envelope. A failure's text must be a bare reason
	// code; ErrPluginSecretRetry leaves the directive pending.
	SetPluginSecret func(ctx context.Context, d PluginSecretDirective) (string, error)
	// SetPerTillValue handles "set_till_plugin_setting" (shop-config-v1 4.4,
	// ut-docs#7436) on any till: same error rules as SetPluginSecret.
	SetPerTillValue func(ctx context.Context, d PerTillDirective) (string, error)
	// StartPluginAction handles "run_plugin_action" (4.5): it checks the
	// directive, stores the in-flight marker and starts a worker, never waiting
	// for the plugin; the worker stores the result, then calls done, which posts
	// it. PluginActionRunning tells a live run from a marker left by a restart.
	StartPluginAction   func(ctx context.Context, d PerTillDirective, done func()) (PluginActionStart, string)
	PluginActionRunning func(directiveID string) bool
	// The custom role directives (ADR-0128 §3, ut-docs#3165): main-till
	// only. SaveRole creates or replaces an origin='cloud' role and its
	// complete grant set; DeleteRole removes one no user holds. Each runs
	// in one write transaction, audited and idempotent.
	SaveRole   func(ctx context.Context, r RoleDirective) (string, error)
	DeleteRole func(ctx context.Context, r RoleDirective) (string, error)
	// RenameTill handles "rename_till" (ut-docs#3272): the owner renamed
	// THIS till in the cloud (my. or the portal). Payload {device_id, name};
	// Tick already skipped it unless device_id is this till's own, so it
	// applies on the main till and on an additional till alike (not
	// main-till only). The hook (pages.cloudRenameTill) validates the name
	// like the Settings rename — refusing, never truncating, so the name the
	// till reports back equals the cloud's — then writes the key
	// enroll.DeviceName reads for this till's role, audited. An unchanged
	// name is applied with no write.
	RenameTill func(ctx context.Context, name string) (string, error)
	// SaveShopDetails handles "save_shop_details" (ut-docs#7725): the owner
	// edited the shop details on my. The cloud never writes its copy
	// itself; it queues {request_id, base_rev, values} (values: a JSON object
	// string of ONLY the changed fields, "" clears one) for the main till,
	// which applies each field the till has not changed since it last saw the
	// cloud copy and keeps the rest (the till wins). The returned message is
	// the short result JSON {"applied":[...],"kept":[...]}: no values.
	SaveShopDetails func(ctx context.Context, baseRev int64, values map[string]string) (string, error)
	// PrintReport handles "print_report" (ut-docs#2537): print a report
	// the cloud already computed on this till's receipt printer. Tick
	// already skipped it unless its device_id is this till's own, so it
	// applies on the main till and on an additional till alike; apply has
	// decoded and bounded the payload (decodePrintReport). The hook
	// (pages.cloudPrintReport) only lays it out and prints — it never
	// recomputes — and returns an error (the directive's failure message)
	// when no printer is configured or the print fails, never a silent
	// "applied".
	PrintReport func(ctx context.Context, r PrintReport) (string, error)
	// KioskUnlock handles "kiosk_unlock" (ut-docs#3466, ADR-0142 D3): the
	// owner (or staff admin, both with step-up) asked from the cloud to
	// release THIS till's self-order kiosk pin. Payload {device_id} only;
	// Tick already skipped it unless device_id is this till's own, so it
	// applies on a main and an additional till alike (not main-till only,
	// D1). directiveID and createdBy are the directive's own id and
	// created_by, for the till's audit row. The hook
	// (pages.cloudKioskUnlock) re-checks display.mode = self_order itself —
	// the cloud's own check is a UX guard, this is the boundary — and
	// returns the refusal reason (not_self_order, kiosk_appliance,
	// not_supported, no_shell) as its error.
	KioskUnlock func(ctx context.Context, directiveID, createdBy string) (string, error)
	// GuestOrder handles "guest_order" (ut-docs#4337, ADR-0159 §5): an
	// order a guest placed on the cloud table page. Main-till only; apply
	// has decoded and bounded the payload (decodeGuestOrder), which is
	// still untrusted — the hook (pages.cloudGuestOrder) re-resolves the
	// table token, every item, variant and option against the till's own
	// database, prices the order from the till's catalogue on a fresh
	// basket engine (never the cashier's or the kiosk's) and parks it as a
	// pay-at-counter held order. A refusal is returned as
	// GuestOrderOutcome.Refusal (nothing written); a non-nil error is an
	// internal failure and leaves the directive pending for the next tick.
	GuestOrder func(ctx context.Context, o GuestOrder) (GuestOrderOutcome, error)
	// CatalogItemInLiveBasket, CatalogTaxRateRefused and
	// CatalogItemPhotoReplaced are the till-side rules the cloud catalogue
	// pull (ADR-0162 §4, ut-docs#4463; catalog_pull.go) needs from the
	// pages layer: whether the cashier or kiosk basket holds an item (a
	// tombstoned one is then deactivated, never deleted), the shop
	// country's tax-rate rule, and removing an upload a pulled icon
	// replaced. Nil = none / no restriction / keep the file.
	CatalogItemInLiveBasket func(ctx context.Context, itemID string) (bool, error)
	CatalogTaxRateRefused   func(rateBP int, takeawayBP *int) bool
	// CatalogTakeawayRateMoved and CatalogTakeawayChargeChanged keep the
	// charged takeaway rate in step with a pulled tax code (catalogpull.Options).
	CatalogTakeawayRateMoved     func(ctx context.Context, tx *sql.Tx, taxCodeID string, from, to data.TaxRates) (bool, error)
	CatalogTakeawayChargeChanged func()
	CatalogItemPhotoReplaced     func(itemID, clearedPath string)
	// DeviceExtra contributes extra fields to the device report (e.g. the
	// current theme + the themes this till can switch to, so the cloud can
	// render a real design picker instead of a raw key/value form). Keys must
	// not collide with the fixed report fields.
	DeviceExtra func(ctx context.Context) map[string]any
	// StateSalt, when non-nil, returns bytes folded into the check-in state
	// hash only, never sent (ut-docs#7617). A report gate whose lists are
	// skipped by the hash (GatedReportKeys) puts its content fingerprint
	// here, so a content change forces the POST while a refresh-only re-send
	// does not. It must not block.
	StateSalt func(ctx context.Context) []byte
	// ReportPosted, when non-nil, runs on the check-in goroutine right after
	// a /v1/stores/sync POST of this tick's body got a 2xx (also after the
	// same-tick follow-up report POST). Never on a 304 tick: the report gates
	// mark a list "sent" only when a POST really carried it. It must not
	// block.
	ReportPosted func()
	// Kick, when non-nil, asks Start's loop for a check-in now (ADR-0117
	// §4, ut-docs#2824: a cloud-link nudge). Single-flight by
	// construction: the loop reads it only between check-ins, so a kick
	// while one runs schedules exactly one more — the sender makes it a
	// capacity-1 channel and sends without blocking, which coalesces any
	// number of kicks into that one. Ignored while the loop is backing off
	// after a failure, so a nudge can never beat the backoff or a
	// Retry-After; a kick left pending then is satisfied by the check-in
	// the backoff ends in (the loop drains it as each check-in starts).
	Kick <-chan struct{}
	// BeforeTick, when non-nil, runs on Start's goroutine as each check-in
	// starts: after any pending Kick was drained (this check-in satisfies
	// it), before the POST. A kick seen before BeforeTick is covered by the
	// check-in that follows; one after it runs one more (ut-docs#2893: the
	// main till relays a cloud nudge to its replicas only after a check-in
	// that started after the nudge). It must not block.
	BeforeTick func()
	// AfterTick, when non-nil, is told each check-in's outcome on Start's
	// goroutine (the cloud link re-reads its tier and role after every
	// check-in, ADR-0117 §1). contacted is true only when the check-in
	// really reached the cloud — false for an unregistered till's skip, an
	// unpaid till's gated skip (ADR-0148) and for a failed POST — so only a real contact lifts the link's "wait for
	// the next check-in". It must not block.
	AfterTick func(ctx context.Context, contacted bool, err error)
	// ReportPostFailed, when non-nil, runs on the check-in goroutine when a
	// same-tick follow-up device-report POST (ut-docs#5614) failed. Such a
	// tick still ends contacted=true, err=nil, so AfterTick alone cannot tell
	// that the report the follow-up rebuilt never reached the cloud: a report
	// gate uses this to not record that version as sent (ut-docs#2562). It
	// must not block.
	ReportPostFailed func()
	// LinkVersion, when non-nil, returns the newest link_version the cloud
	// link has seen in a hello or nudge (0 = none) — ADR-0117 §3,
	// ut-docs#2827. A version newer than the one the last successful POST
	// processed makes the next check-in POST without asking (checkin.go);
	// the link records it before it kicks. Must not block.
	LinkVersion func() int64
	// MainDesignation, when non-nil, runs on the check-in goroutine with the
	// main till the cloud vouched for in a 200 check-in answer (ADR-0234
	// section 5, ut-docs#7374). The hook decides whether this till follows
	// (tills.main_handover_enabled) and never blocks a sale (ADR-0003).
	MainDesignation func(ctx context.Context, d handover.Designation)
	// ShopCurrency, when non-nil, reconciles this till's currency with the
	// shop currency the cloud set for a my.-born store (ADR-0163 amendment
	// 2026-10-16, ut-docs#4539; pages.reconcileShopCurrency): adopt it
	// before the first sale, otherwise report the mismatch. Called once per
	// tick that reached the cloud, after the sync response's entitlement
	// block was cached, so it reads the fresh cache — a 402
	// plan_required's cached block included (shopCurrencyAfterRefusal).
	// Never on a failed tick, a block-less 402 or a gated (skipped) tick.
	// Best-effort: it logs, it never fails the tick. Nil = unsupported.
	ShopCurrency func(ctx context.Context)
	// NoticeLang, when non-nil, returns the till's UI locale for the notices
	// pull (ADR-0176 §4 "lang"). Nil = "en".
	NoticeLang func() string

	// fetchCatalogImage is set by tick (it needs the cloud endpoint and
	// credential from cfg) and bound into each set_catalog_image's
	// CatalogImage.Fetch. Nil when apply runs without a tick.
	fetchCatalogImage func(ctx context.Context, sha string) ([]byte, error)
}

type directive struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
	// CreatedBy is the cloud's queuing actor, when the cloud sends it (the
	// user directives' audit provenance); "" otherwise.
	CreatedBy string `json:"created_by"`
	// ServerTime is the cloud's clock when it served this directive (the
	// sync response's server_time); zero when the cloud did not send it.
	// adjust_stock count mode (ut-docs#4749) converts the cloud's
	// counted_at into the till's clock with it.
	ServerTime time.Time `json:"-"`
	// ReceivedAt is the till's clock when the sync response arrived; with
	// ServerTime it gives the clock offset at receipt, not at apply time.
	ReceivedAt time.Time `json:"-"`
}

// ReceiveStockRequest is one adjust_stock type=receive directive: Quantity
// is above zero, CostPrice the unit cost in minor units (0 = none).
type ReceiveStockRequest struct {
	ItemID, VariantID, LocationID string
	Quantity                      float64
	CostPrice                     int64
	Reason                        string
}

// MaxReceiveCostMinor bounds a receipt's unit cost: the till's item price
// ceiling (data.maxItemPriceMinor), the cloud's claims.MaxStockCostMinor.
const MaxReceiveCostMinor = 999_999_999

// CountStockRequest is one adjust_stock count-mode directive: Target is the
// counted quantity as of CountedAt (the cloud's clock). CloudNow is the
// cloud's clock when it served the directive, zero when unknown; the hook
// uses it to convert CountedAt into the till's clock and to report skew.
type CountStockRequest struct {
	ItemID, VariantID, LocationID string
	Target                        float64
	CountedAt                     time.Time
	CloudNow                      time.Time
	ReceivedAt                    time.Time // the till's clock when CloudNow was received
	Reason                        string
}

// ModifierGroupOption is one option inside an upsert_modifier_group
// directive's "options" payload field, decoded by modifierGroupOptions
// below. PriceDeltaMinor is already the raw int64 minor-units integer
// convention (internal/money's DB-boundary shape) — money never rides as a
// float here.
type ModifierGroupOption struct {
	Name            string
	PriceDeltaMinor int64
}

// errTickPanicked is the error of a tick that panicked (ut-docs#8773).
var errTickPanicked = errors.New("sync round panicked")

// tickFn is tick; tests replace it.
var tickFn = tick

// safeTick runs one round and turns a panic into its error, so that the loop
// goes on to the next round instead of ending until the till restarts.
func safeTick(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) (contacted bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("cloudsync: sync round panicked: %v\n%s", r, debug.Stack())
			contacted, err = false, fmt.Errorf("%w: %v", errTickPanicked, r)
		}
	}()
	return tickFn(ctx, cfg, db, hooks)
}

// runJob runs one job of a round; a panic in it is logged and the round goes
// on with the next job.
func runJob(name string, job func()) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("cloudsync: %s panicked: %v\n%s", name, r, debug.Stack())
		}
	}()
	job()
}

// syncRound is one turn of Start's loop. Each part has its own recover: the
// loop goes on whatever one of them does.
func syncRound(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) error {
	if hooks.BeforeTick != nil {
		runJob("before the round", hooks.BeforeTick)
	}
	contacted, err := safeTick(ctx, cfg, db, hooks)
	logTickError(err)
	// ADR-0289: only after a check-in that reached the cloud, so the till's
	// contact rules decide when this may run at all. Before AfterTick, which
	// raises what was pulled. A check-in refused for the plan (402) reached it
	// too: a shop without a sync plan is asked this way, and a shop whose
	// service was stopped for want of an acceptance sends it this way.
	_, refused := planRequired(err)
	if contacted && err == nil || refused {
		accepted := false
		runJob("terms notices", func() { accepted = syncTermsNotices(ctx, cfg, data.NewSettingsRepo(db), hooks.NoticeLang) })
		if accepted && refused {
			// The reason for the refusal may be gone: ask once more now, so
			// the service comes back by itself.
			OpenOperatorWindow(time.Minute)
			contacted, err = safeTick(ctx, cfg, db, hooks)
			logTickError(err)
		}
	}
	if hooks.AfterTick != nil {
		runJob("after the round", func() { hooks.AfterTick(ctx, contacted, err) })
	}
	return err
}

// tick runs one full sync round (heartbeat up, directives down, apply,
// report) and says whether the cloud was really contacted: true
// once the /v1/stores/sync POST succeeded, false for an unregistered
// till's early return or an unpaid till's gated one (ADR-0148; nil error,
// no contact) and for any failure.
func tick(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) (contacted bool, err error) {
	// ut-docs#5058: a replaced till records it on the first such answer.
	defer func() {
		recordReplaced(ctx, db, err)
		reportTickRefusal(err, contacted)
	}()
	// Issue-report uploads (ADR-0022, spec 012) get a chance on EVERY tick,
	// before the registration/connectivity gates below — ut-docs#637 review:
	// this used to sit at the tail of Tick (see the pull side, still there),
	// which meant an unregistered till (early return just below) or one
	// whose /v1/stores/sync call is failing (the pushSync error return
	// further down) never reached it at all — exactly the two cases this
	// ticket's "surfaced as failing" gate exists for, so the failure count
	// it depends on could never advance in either. Safe to run unconditionally
	// here: uploadPendingIssueReports/uploadIssueReport already self-guard on
	// registration internally (no network call when unregistered — see
	// issue_reports.go's own check) and issuereport.Pending() is a pure local
	// disk read.
	runJob("issue reports", func() { uploadPendingIssueReports(ctx, cfg, db) })
	// Diagnostic-mode batches (ADR-0092 §4, ut-docs#2169) ride the same
	// slot for the same reasons: the flush to disk must happen even when
	// unregistered (the ring is time/size-capped, so a stalled flush loses
	// events), and the upload self-guards on registration inside.
	runJob("diagnostics", func() { uploadPendingDiagnostics(ctx, cfg, db) })

	if !enroll.HasCredentials(cfg) {
		// No store identity at start, no start-up check-in this run
		// (ADR-0148 amendment §1; ADR-0015's lazy registration unchanged).
		disarmStartupCheckin()
		return false, nil // not registered — nothing further to sync
	}

	settings := data.NewSettingsRepo(db)
	noteWebsiteOrders(ctx, settings) // review N2: faster check-in while on
	// ADR-0148 (ut-docs#3615): only a paid store checks in periodically; an
	// unpaid one only inside an operator window, or once at start-up when
	// its version or the local date changed since its last answered
	// check-in (amendment, ut-docs#3673; takeStartupCheckin). A gated
	// tick is quiet: no network, no warning, not an error (the scheduler
	// keeps its normal cadence and no sync-error chip appears).
	now := operatorNow()
	windowSeen := operatorDeadlineNS.Load()
	unpaid := !syncAllowedFn(ctx, settings)
	// Amendment 2026-10-14 (ut-docs#4285): a lapsed or recently paid till
	// also checks in once an hour (renewalWatchDue), so a renewal done in
	// the cloud admin reaches it by itself.
	// ADR-0200: a shop that switched "Send usage facts" off gets no start-up
	// check-in (its operator window and renewal watch are cloud features it
	// asked for, and stay).
	// ut-docs#7740: an unacknowledged objection (the stop itself, or a
	// tier-2 withdrawal) still earns this start's check-in.
	pending := objectionPending(ctx, settings)
	startupArmed := startupCheckinArmedAt.Load()
	startupDue := startupCheckinAllowed(ctx, cfg, settings) && takeStartupCheckin(ctx, settings, now, pending)
	if unpaid && !startupDue && !operatorWindowOpen(now) && !renewalWatchDue(ctx, settings, now) {
		return false, nil
	}

	// ADR-0117 §3 (ut-docs#2827): the conditional check-in decides whether
	// this tick needs the full POST. The body is built first because its
	// till-state part is what the hash covers. An unpaid check-in skips the
	// GET and POSTs (planUnpaidCheckin).
	handled := func() {}
	if hooks.CheckinStarted != nil {
		handled = hooks.CheckinStarted(ctx)
	}
	req := buildSyncRequest(ctx, cfg, settings, hooks)
	nc := newNoticeClient(db, settings, hooks)
	nc.attach(ctx, &req)
	// ADR-0200: waiting change events ride this POST (never in the state hash).
	events := attachChangeEvents(ctx, cfg, db, settings, &req)
	sum, hashErr := stateHash(req.devices, req.stateSalt)
	var plan checkinPlan
	if unpaid {
		plan = planUnpaidCheckin(ctx, settings, sum)
	} else if plan, err = planCheckinWith(ctx, cfg, settings, sum, hashErr != nil, hooks.LinkVersion, nc, hooks.MainDesignation); err != nil {
		if _, ok := planRequired(err); ok {
			// A lapse learned from the GET is this start's contact: no
			// start-up check-in follows it (amendment §4).
			closeOperatorWindow(windowSeen)
			disarmStartupCheckin()
			shopCurrencyAfterRefusal(ctx, hooks, err)
			err = markGatedRefusal(ctx, settings, err)
		}
		return false, err
	}
	var dirs []directive
	if events.pending() {
		plan.post = true // a waiting event is never lost behind a 304
	}
	if !plan.post && req.stopMarked && enroll.StopReportPending(ctx, settings) && forceStopPostOnce(req.stopStamp) {
		// An unacknowledged stop does not sit behind a 304: one forced POST
		// per process start per stamp; after that the 10-minute floor carries
		// the marker (a cloud that never acks must not get a POST per tick).
		plan.post = true
	}
	if !plan.post {
		recordLastCheckin(ctx, settings, now) // a 304: the cloud answered
	}
	if plan.post {
		dirs, err = pushSync(ctx, cfg, settings, req)
		_, refused := planRequired(err)
		if err == nil || refused {
			// Only a 2xx or a 402 means the cloud has the events (ADR-0200).
			events.ack(ctx)
			recordLastCheckin(ctx, settings, now)
			ackShopDetailsWithdrawal(ctx, settings, req)
		}
		if unpaid && (err == nil || refused) {
			// Only a 2xx or a 402 records the unpaid check-in: the cloud saw
			// this till (amendment §2). Any other answer, or none, records
			// nothing; the next trigger tries again.
			recordUnpaidCheckin(ctx, settings, now)
		}
		if err != nil {
			if startupDue && pending && !refused && !answeredByCloud(err) {
				// A forced start-up delivery that got no HTTP answer did not
				// happen: re-arm it (same window, scheduler backoff) so a later
				// tick of this start retries (ut-docs#7740 M2).
				startupCheckinArmedAt.CompareAndSwap(nil, startupArmed)
			}
			if refused {
				// No retry until the next trigger (§4).
				closeOperatorWindow(windowSeen)
				disarmStartupCheckin()
				shopCurrencyAfterRefusal(ctx, hooks, err)
				err = markGatedRefusal(ctx, settings, err)
			}
			return false, err
		}
		plan.done(cfg)
		if hooks.ReportPosted != nil {
			hooks.ReportPosted()
		}
	}
	// The cloud answered (a POST whose block is now cached, or a
	// conditional check-in that found nothing changed and leaves the cache
	// as the last POST wrote it): reconcile the till's currency with the
	// shop's (ADR-0163 amendment 2026-10-16, ut-docs#4539).
	if hooks.ShopCurrency != nil {
		hooks.ShopCurrency(ctx)
	}
	// Catalog/inventory up-sync rides the same tick, but only when the shop's
	// data actually changed (hash gate) — most ticks send nothing. Replicas
	// skip it entirely: their catalog mirrors the primary (ADR-0011), so the
	// primary's snapshot is the shop's snapshot.
	primaryURL, _, _ := settings.Get(ctx, "sync.primary_url")
	isMainTill := strings.TrimSpace(primaryURL) == ""
	// refusedMidTick is set once a push gets 402 plan_required: the store
	// lapsed after this tick's 200 sync. pushRefused has cached its block
	// when it carried one (closing the ADR-0148 gate); either way the rest
	// of this tick's snapshot pushes would only be refused too
	// (ut-docs#4385).
	refusedMidTick := false
	wasInSync := catalogInSync()
	if isMainTill {
		var err error
		if wasInSync, err = pushMainSnapshot(ctx, cfg, db, hooks.ItemTilePositions); err != nil {
			refusedMidTick = pushRefused(ctx, settings, err, windowSeen)
			logPushError("snapshot push", err)
		}
		// Order-tracking rows ride the same primary-only gate (ADR-0070),
		// but for the CLOUD's storage model, not the shop's data model:
		// the relay replaces a store's whole row set on every push
		// (ADR-0070 decision 2) and every till of a shop shares one
		// marketplace StoreID, so a second pusher would delete the first's
		// rows every tick. Exactly one till per shop may push; the primary
		// is that till. A replica's orders reach it with their tracking
		// token: a sale on the LAN sale journal, a pay-at-counter order as
		// a held sale (ut-docs#4238).
		if !refusedMidTick {
			if err := pushOrderTrackingIfChanged(ctx, cfg, db); err != nil {
				refusedMidTick = pushRefused(ctx, settings, err, windowSeen)
				logPushError("order tracking push", err)
			}
		}
		// Daily sales rollups (ADR-0111, ut-docs#2535) ride the same
		// primary-only gate: the primary holds the shop's full sales journal
		// (a replica's sales are journaled onto it, keyed by their till_id),
		// so it alone uploads every till's rollup — a replica pushing too
		// would double-report its own sales. Throttled and self-logging;
		// never fails the tick.
		pushSalesAggregates(ctx, cfg, db)
		// The held sales journal (ADR-0276, ADR-0255 class 6): same gate, same
		// rule: throttled, paused while the cloud says the class is off for
		// this shop, never fails the tick.
		pushSalesJournal(ctx, cfg, db)
		// Customers and promotions held in the cloud (ADR-0276): same gate.
		pushCustomersCloud(ctx, cfg, db)
		pushPromotionsCloud(ctx, cfg, db)
	}
	// ut-docs#4768 (channel-order-action.md "Upload order"): the main till's queued
	// channel order actions go up after the check-in answered and BEFORE this tick's
	// channel_order(_update) directives are applied, so an action is judged against the
	// cloud's newest state and its answer's `current` is applied first (a directive of
	// the same revision is then ignored). Runs on a 304 tick too: the queue does not
	// depend on catalogue changes. Logged, never returned.
	if !refusedMidTick {
		// A non-main or unenrolled till blocks its stranded rows inside (finding 2).
		uploadChannelOrderActions(ctx, cfg, db, hooks)
	}
	// ut-docs#6583: an item's "unavailable until" that has passed is cleared (and the
	// neutral signal queued) on every tick, 304 included; local, never fails the tick.
	expireDeliveryAvailability(ctx, db, time.Now())
	// ... and the queued neutral availability / service signals go up (main till, enrolled).
	uploadDeliverySignals(ctx, cfg, db, time.Now())
	// Archived reports (ADR-0147 §2, ut-docs#574): only in retention mode
	// cloud/both, from EVERY till — report_archive is per-till and not
	// synced, so each till uploads its own Z chain, an additional till under
	// its own till_id (ut-docs#4438, ADR-0147 amendment 2). Throttled and
	// self-logging; never fails the tick.
	pushReportArchives(ctx, cfg, db)
	// The daily package of till and signature records (ADR-0296, ut-docs#8977):
	// main till only, and only while the cloud says that it takes them.
	pushDayRecords(ctx, cfg, db)
	// Image fetches share one budget per tick: after the first
	// transport-level failure (errImageFetchUnreachable) no further fetch is
	// tried this tick, and each affected directive stays pending (no result
	// post) for the next tick — never 100 × catalogImageFetchTimeout, never
	// a mass "failed" the owner must re-save by hand.
	imageRouteDown, fetchDeferred := false, false
	hooks.fetchCatalogImage = func(ctx context.Context, sum string) ([]byte, error) {
		if imageRouteDown {
			fetchDeferred = true
			return nil, errImageFetchUnreachable
		}
		b, err := fetchCatalogImage(ctx, cfg, sum)
		if errors.Is(err, errImageFetchUnreachable) {
			imageRouteDown, fetchDeferred = true, true
		}
		return b, err
	}
	var applied appliedKinds
	// guest_order (ADR-0159 §5): at most maxGuestOrdersPerTick per tick —
	// each one may take a few DB writes and a fiscal start — and the ids
	// this tick already answered, so the retry pass below doesn't post the
	// same result twice in one tick.
	guestOrders := 0
	guestAnswered := map[string]bool{}
	for _, d := range dirs {
		if !isMainTill && mainTillOnlyTypes[d.Type] {
			// Contract §3: a satellite till leaves these pending for the
			// main till — no apply, and no result post that would resolve
			// them as failed.
			// Logged once per directive id (review finding 5), not on
			// every tick while it waits for the main till.
			if firstSatelliteSkip(d.ID) {
				logging.L().Infof("cloudsync: directive %s (%s) skipped: main till only", d.ID, d.Type)
			}
			continue
		}
		if reason := deviceTargetSkipReason(d); reason != "" {
			// A device-targeted directive (rename_till ut-docs#3272,
			// print_report ut-docs#2537, kiosk_unlock ut-docs#3466,
			// set_till_plugin_setting / run_plugin_action ut-docs#7436 —
			// deviceTargetedTypes) addressed to another till (or to none)
			// stays pending for its target — no apply, no result post.
			// Logged once per directive id; an own id not known yet is not
			// remembered, so the real reason is still logged once the id
			// is known.
			if ownDeviceID() == "" {
				logging.L().Infof("cloudsync: directive %s (%s) skipped: %s", d.ID, d.Type, reason)
			} else if firstTargetSkip(d.ID) {
				logging.L().Infof("cloudsync: directive %s (%s) skipped: %s", d.ID, d.Type, reason)
			}
			continue
		}
		if d.Type == "import_customers" {
			handleImportCustomers(ctx, cfg, d, hooks)
			continue
		}
		if d.Type == "save_customer" || d.Type == "erase_customer" {
			handleCustomerChange(ctx, cfg, db, d, hooks)
			continue
		}
		if d.Type == "guest_order" {
			// An order for pickup stays pending until a person answers it, so
			// it never takes the place of a table's order.
			if d.Payload["kind"] != "pickup" {
				if guestOrders >= maxGuestOrdersPerTick {
					// Left pending with no result post: the cloud delivers it
					// again on the next check-in.
					continue
				}
				guestOrders++
			}
			if id, _ := d.Payload["guest_order_id"].(string); id != "" {
				guestAnswered[strings.TrimSpace(id)] = true
			}
			handleGuestOrder(ctx, cfg, db, d, hooks)
			continue
		}
		if d.Type == typePluginAction {
			handlePluginAction(ctx, cfg, db, d, hooks)
			continue
		}
		handleGenericDirective(ctx, cfg, db, d, hooks, &fetchDeferred, &applied)
	}
	handled()
	// Tries marks of plugin_event directives the cloud withdrew go after a
	// week, also when no event is not ready (review S2). One prefix read.
	forgetStalePluginEventTries(ctx, data.NewSettingsRepo(db), notYetNow().UTC())
	// A guest_order result the cloud did not acknowledge on an earlier tick
	// is re-posted until it answers 200 or 404 (ADR-0159 §4). Only the main
	// till applies guest orders, so only it holds such results.
	if isMainTill {
		retryGuestOrderResults(ctx, cfg, db, guestAnswered)
	}
	// ADR-0162 §4 (ut-docs#4463): on a cloud-master store the main till
	// pulls the cloud's catalogue after a check-in POST that reached the
	// cloud (plan.post: a 304 means nothing changed — every catalogue write
	// bumps link_version). Never a replica (it gets the rows over LAN
	// sync), never after a mid-tick 402. A pull failure is logged and
	// retried on the next trigger; it never fails the check-in.
	if isMainTill && plan.post && !refusedMidTick && pullCloudCatalog(ctx, cfg, db, hooks) {
		applied.catalog = true
	}
	// ADR-0169 §8 (ut-docs#4763): the main till of a cloud-master store
	// uploads its changed on-hand rows after a check-in that reached the
	// cloud, after the catalogue pull/upload above (so a just-created item's
	// cloud link exists). Logged, never returned: the marks stay and the next
	// trigger retries, so it can never fail the check-in (or a sale, which
	// only writes the marks).
	if isMainTill && !refusedMidTick {
		uploadCloudStock(ctx, cfg, db)
	}
	// ADR-0270 section 4 (ut-docs#8637): the main till sends its queued
	// plugin snapshots. Logged, never returned: the rows stay queued.
	if isMainTill && !refusedMidTick {
		uploadPluginSnapshots(ctx, cfg, db)
	}
	// Fresh data in the same tick (contract §3.6): a catalog change the
	// cloud just made is reported back now, not a tick later. The hash gate
	// makes this free when nothing actually changed.
	if isMainTill && applied.catalog && !refusedMidTick {
		if err := pushSnapshotIfChanged(ctx, cfg, db, hooks.ItemTilePositions); err != nil {
			pushRefused(ctx, settings, err, windowSeen)
			logPushError("snapshot push after directives", err)
		}
	}
	// Same for this till's own device report (ut-docs#5614): a setting, theme,
	// quick-button layout or name a directive just changed reaches the cloud
	// now, not a tick later. Any till (whichever applied it). Hash-gated;
	// a failure is logged and the next check-in carries it (its 304 sees the
	// changed state hash).
	// A catalogue the cloud just stopped accepting is reported now too
	// (ut-docs#8365): guests must not read its old allergens until the next
	// tick. Accepted again can wait for that tick.
	if reportAfterDirectives(applied.deviceReport, isMainTill, wasInSync, catalogInSync(), refusedMidTick) {
		if err := pushDeviceReportIfChanged(ctx, cfg, settings, hooks, sum, hashErr == nil); err != nil {
			pushRefused(ctx, settings, err, windowSeen)
			logPushError("device report after directives", err)
			if hooks.ReportPostFailed != nil {
				hooks.ReportPostFailed()
			}
		}
	}
	// Issue-reporter status pull (ADR-0022, spec 012, ut-docs#348): the
	// cloud's per-report statuses come down onto the retained
	// issue_reports_sent rows so /my-reports shows what became of each
	// report. Best-effort, same "leave it and retry next tick" spirit as
	// everything above. The upload direction moved to the top of Tick
	// (ut-docs#637) — this pull direction correctly stays gated behind
	// registration/connectivity above: there is nothing to pull without
	// them. A 304 tick skips it too (ut-docs#2827): it is a network read
	// every time, and the check-in's floor POST brings it back within
	// checkinFloor.
	// Report definitions as data (ADR-0280 §3.3, ut-docs#7947): the shop's
	// own reports and the report plugins the cloud wants here. The cloud's
	// dynamic_reports_enabled switch (404) and plan (403) gate it; a failure
	// keeps the cached definitions and never fails the check-in.
	if plan.post && !refusedMidTick {
		syncReportFeed(ctx, cfg, db, hooks.ReportPlugins)
	}
	if plan.post && issueStatusPullDue(ctx, db, settings, checkinNow()) {
		if pullIssueReportStatuses(ctx, cfg, db) {
			markIssueStatusSwept(ctx, settings, checkinNow())
		}
	}
	return true, nil
}

// maxCategoryLinkIDs bounds update_category's id lists: each id costs a
// lookup + insert inside the till's single write transaction, so an
// unbounded list from the cloud could hold the write lock long enough to
// fail sale-side writes. Matches the cloud's own queue-time cap.
const maxCategoryLinkIDs = 200

// apply routes one directive to its hook. Unknown types and nil hooks fail
// cleanly so the cloud shows WHY nothing happened.
// statusRetry is apply's status for a directive that failed for a reason on
// this till that may pass: nothing is stored or posted, the cloud delivers it
// again (handleGenericDirective).
const statusRetry = "retry"

func apply(ctx context.Context, d directive, hooks Hooks) (status, msg string) {
	str := func(k string) string { v, _ := d.Payload[k].(string); return strings.TrimSpace(v) }
	// JSON numbers decode as float64; tolerate string form too.
	num := func(k string) (int64, bool) {
		switch v := d.Payload[k].(type) {
		case float64:
			return int64(v), true
		case string:
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n, err == nil
		}
		return 0, false
	}
	// strs decodes a JSON-array-encoded STRING payload field into an ordered
	// []string, trimming whitespace and dropping blank entries. The array
	// rides inside one string field, not as a raw JSON array value — the
	// cloud side's generic queueDirective field check requires
	// payload[field].(string) (see claims.DirectiveTypes' own doc comment
	// on "set_quick_button_layout"), the same "JSON array inside a string
	// field" shape apply_design/set_setting already use on the portal side.
	// A payload field that isn't a string, or doesn't decode as a JSON
	// array (missing, wrong type, malformed) returns nil rather than
	// guessing — the dispatch below then reports "missing barcodes" instead
	// of silently reinterpreting the payload.
	strs := func(k string) []string {
		raw, ok := d.Payload[k].(string)
		if !ok {
			return nil
		}
		var arr []string
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			return nil
		}
		out := make([]string, 0, len(arr))
		for _, s := range arr {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	fnum := func(k string) (float64, bool) {
		switch v := d.Payload[k].(type) {
		case float64:
			return v, true
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return f, err == nil
		}
		return 0, false
	}
	var err error
	switch d.Type {
	case "set_setting":
		if hooks.SetSetting == nil {
			return "failed", "set_setting is not supported on this till"
		}
		key := str("key")
		if key == "" {
			return "failed", "missing setting key"
		}
		msg, err = hooks.SetSetting(ctx, key, str("value"))
	case "set_till_setting":
		if hooks.SetTillSetting == nil && hooks.SetTillSettingCond == nil {
			return "failed", "set_till_setting is not supported on this till"
		}
		key := str("key")
		if key == "" {
			return "failed", "missing setting key"
		}
		var expect *string
		if raw, present := d.Payload["expect"]; present && raw != nil {
			e, ok := raw.(string)
			if !ok {
				return "failed", "expect must be a string"
			}
			expect = &e
		}
		if hooks.SetTillSettingCond != nil {
			cond, ok := tillSettingCondFrom(d.Payload)
			if !ok {
				return "failed", "ver and base_ver must be whole numbers of at least 1, base_origin cloud or till, tier a string"
			}
			msg, err = hooks.SetTillSettingCond(ctx, key, str("value"), expect, cond)
			break
		}
		msg, err = hooks.SetTillSetting(ctx, key, str("value"), expect)
	case "install_plugin":
		if hooks.InstallPlugin == nil {
			return "failed", "install_plugin is not supported on this till"
		}
		id := str("listing_id")
		if id == "" {
			return "failed", "missing listing_id"
		}
		msg, err = hooks.InstallPlugin(ctx, id)
	case "remove_plugin":
		if hooks.RemovePlugin == nil {
			return "failed", "remove_plugin is not supported on this till"
		}
		id := str("plugin_id")
		if id == "" {
			return "failed", "missing plugin_id"
		}
		msg, err = hooks.RemovePlugin(ctx, id)
	case "set_price":
		if hooks.SetPrice == nil {
			return "failed", "set_price is not supported on this till"
		}
		id := str("item_id")
		if id == "" {
			return "failed", "missing item_id"
		}
		price, ok := num("price_minor")
		if !ok || price < 0 {
			return "failed", "missing or invalid price_minor"
		}
		msg, err = hooks.SetPrice(ctx, id, price)
	case "adjust_stock":
		if m, present := d.Payload["mode"]; present {
			mode, isText := m.(string)
			if !isText {
				return "failed", "unsupported adjust_stock mode"
			}
			switch mode {
			case "", "delta":
			case "count":
				return applyCountStock(ctx, d, hooks)
			default:
				return "failed", "unsupported adjust_stock mode"
			}
		}
		if hooks.AdjustStock == nil {
			return "failed", "adjust_stock is not supported on this till"
		}
		id := str("item_id")
		if id == "" {
			return "failed", "missing item_id"
		}
		delta, ok := fnum("qty_delta")
		if !ok || delta == 0 {
			return "failed", "missing or zero qty_delta"
		}
		// Optional (ut-docs#3643): absent or blank → "" and the till picks
		// the location as before, so an older cloud keeps working.
		var variantID, locationID string
		if v, ok := payload(d.Payload).optStr("variant_id"); !ok {
			return "failed", "invalid variant_id"
		} else if v != nil {
			variantID = *v
		}
		if v, ok := payload(d.Payload).optStr("location_id"); !ok {
			return "failed", "invalid location_id"
		} else if v != nil {
			locationID = *v
		}
		// type (ut-docs#4795): absent, "" or "adjust" is the signed adjustment
		// above; "receive" is goods in, with an optional cost. Anything else
		// fails rather than being read as an adjustment.
		typ := "adjust"
		if v, present := d.Payload["type"]; present {
			s, isText := v.(string)
			if !isText || (s != "" && s != "adjust" && s != "receive") {
				return "failed", "unsupported adjust_stock type"
			}
			if s != "" {
				typ = s
			}
		}
		var cost int64
		if c, present := d.Payload["cost_price"]; present {
			f, isNum := c.(float64)
			if typ != "receive" || !isNum || f != math.Trunc(f) || f < 0 || f > MaxReceiveCostMinor {
				return "failed", "invalid cost_price"
			}
			cost = int64(f)
		}
		if typ == "receive" {
			if hooks.ReceiveStock == nil {
				return "failed", "stock receipts are not supported on this till"
			}
			if delta < 0 {
				return "failed", "a stock receipt needs a quantity above zero"
			}
			msg, err = hooks.ReceiveStock(ctx, ReceiveStockRequest{
				ItemID: id, VariantID: variantID, LocationID: locationID,
				Quantity: delta, CostPrice: cost, Reason: str("reason"),
			})
			break
		}
		msg, err = hooks.AdjustStock(ctx, id, variantID, locationID, delta, str("reason"))
	case "rename_item":
		if hooks.RenameItem == nil {
			return "failed", "rename_item is not supported on this till"
		}
		id := str("item_id")
		name := str("name")
		if id == "" || name == "" {
			return "failed", "missing item_id or name"
		}
		msg, err = hooks.RenameItem(ctx, id, name)
	case "deactivate_item":
		if hooks.DeactivateItem == nil {
			return "failed", "deactivate_item is not supported on this till"
		}
		id := str("item_id")
		if id == "" {
			return "failed", "missing item_id"
		}
		msg, err = hooks.DeactivateItem(ctx, id)
	case "create_item":
		if hooks.CreateItem == nil {
			return "failed", "create_item is not supported on this till"
		}
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		price, ok := num("price_minor")
		if !ok || price < 0 {
			return "failed", "missing or invalid price_minor"
		}
		msg, err = hooks.CreateItem(ctx, name, price, str("barcode"))
	case "add_barcode":
		if hooks.AddBarcode == nil {
			return "failed", "add_barcode is not supported on this till"
		}
		id := str("item_id")
		barcode := str("barcode")
		if id == "" || barcode == "" {
			return "failed", "missing item_id or barcode"
		}
		msg, err = hooks.AddBarcode(ctx, id, barcode)
	case "fiscal_tse_ready":
		if hooks.FiscalTSEReady == nil {
			return "failed", "fiscal_tse_ready is not supported on this till"
		}
		// Deliberately payload-less (ADR-0053 Decision 1): the directive is
		// a non-secret ready signal; no field validation applies.
		msg, err = hooks.FiscalTSEReady(ctx)
	case "diagnostic_mode_revoke":
		if hooks.DiagnosticModeRevoke == nil {
			return "failed", "diagnostic_mode_revoke is not supported on this till"
		}
		id := str("session_id")
		if id == "" {
			return "failed", "missing session_id"
		}
		msg, err = hooks.DiagnosticModeRevoke(ctx, id)
	case "rename_till":
		if hooks.RenameTill == nil {
			return "failed", "rename_till is not supported on this till"
		}
		// device_id was checked in Tick (deviceTargetSkipReason).
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		msg, err = hooks.RenameTill(ctx, name)
	case "save_shop_details":
		if hooks.SaveShopDetails == nil {
			return "failed", "save_shop_details is not supported on this till"
		}
		var values map[string]string
		if raw := str("values"); raw == "" || json.Unmarshal([]byte(raw), &values) != nil || len(values) == 0 || len(values) > 12 {
			return "failed", "values must be a JSON object of the changed fields"
		}
		baseRev, ok := fnum("base_rev")
		if !ok || baseRev < 0 {
			return "failed", "base_rev must be a whole number"
		}
		msg, err = hooks.SaveShopDetails(ctx, int64(baseRev), values)
	case "print_report":
		if hooks.PrintReport == nil {
			return "failed", "print_report is not supported on this till"
		}
		// device_id was checked in Tick (deviceTargetSkipReason).
		r, bad := decodePrintReport(d)
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.PrintReport(ctx, r)
	case "kiosk_unlock":
		if hooks.KioskUnlock == nil {
			return "failed", "kiosk_unlock is not supported on this till"
		}
		// device_id — the payload's only field — was checked in Tick
		// (deviceTargetSkipReason). The id and created_by the till audits
		// come from the directive itself (ADR-0142 D3).
		msg, err = hooks.KioskUnlock(ctx, d.ID, d.CreatedBy)
	case "upsert_category":
		if hooks.UpsertCategory == nil {
			return "failed", "upsert_category is not supported on this till"
		}
		// id is optional (empty = create), color is optional (empty = no
		// colour); only name is required. Palette validation and the
		// create-vs-update decision belong to the hook, not this dispatch.
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		msg, err = hooks.UpsertCategory(ctx, str("id"), name, str("color"))
	case "create_stock_location":
		if hooks.CreateStockLocation == nil {
			return "failed", "create_stock_location is not supported on this till"
		}
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		msg, err = hooks.CreateStockLocation(ctx, name)
	case "rename_stock_location":
		if hooks.RenameStockLocation == nil {
			return "failed", "rename_stock_location is not supported on this till"
		}
		id := str("location_id")
		name := str("name")
		if id == "" || name == "" {
			return "failed", "missing location_id or name"
		}
		msg, err = hooks.RenameStockLocation(ctx, id, name)
	case "set_stock_location_active":
		if hooks.SetStockLocationActive == nil {
			return "failed", "set_stock_location_active is not supported on this till"
		}
		id := str("location_id")
		if id == "" {
			return "failed", "missing location_id"
		}
		// Required, never defaulted: an absent flag must not read as
		// "deactivate".
		active, ok := payload(d.Payload).optBool("active")
		if !ok || active == nil {
			return "failed", "missing or invalid active"
		}
		msg, err = hooks.SetStockLocationActive(ctx, id, *active)
	case "save_kitchen_station":
		if hooks.SaveKitchenStation == nil {
			return "failed", "save_kitchen_station is not supported on this till"
		}
		// id is optional (empty = create); name and destination_type are
		// required. The hook validates the destination vocabulary.
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		dest := str("destination_type")
		if dest == "" {
			return "failed", "missing destination_type"
		}
		msg, err = hooks.SaveKitchenStation(ctx, str("id"), name, dest)
	case "set_kitchen_station_enabled":
		if hooks.SetKitchenStationEnabled == nil {
			return "failed", "set_kitchen_station_enabled is not supported on this till"
		}
		id := str("station_id")
		if id == "" {
			return "failed", "missing station_id"
		}
		// Required, never defaulted: an absent flag must not read as
		// "disable".
		enabled, ok := payload(d.Payload).optBool("enabled")
		if !ok || enabled == nil {
			return "failed", "missing or invalid enabled"
		}
		msg, err = hooks.SetKitchenStationEnabled(ctx, id, *enabled)
	case "set_register_location":
		if hooks.SetRegisterLocation == nil {
			return "failed", "set_register_location is not supported on this till"
		}
		regID := str("register_id")
		if regID == "" {
			return "failed", "missing register_id"
		}
		// Required-present, never defaulted: "" unassigns, so an absent key
		// must not read as "unassign".
		loc, ok := payload(d.Payload).optStr("location_id")
		if !ok {
			return "failed", "invalid location_id"
		}
		if loc == nil {
			return "failed", "missing location_id"
		}
		msg, err = hooks.SetRegisterLocation(ctx, regID, *loc)
	case "update_category":
		if hooks.UpdateCategory == nil {
			return "failed", "update_category is not supported on this till"
		}
		id := str("id")
		if id == "" {
			return "failed", "missing id"
		}
		// Presence-aware: absent → nil (keep), present → value. A present
		// field of the wrong shape fails rather than being read as absent,
		// which would turn a bad edit into a silent partial one.
		optStr := func(k string) (*string, bool) {
			v, present := d.Payload[k]
			if !present {
				return nil, true
			}
			s, ok := v.(string)
			if !ok {
				return nil, false
			}
			s = strings.TrimSpace(s)
			return &s, true
		}
		optIDs := func(k string) (*[]string, bool) {
			v, present := d.Payload[k]
			if !present {
				return nil, true
			}
			raw, ok := v.(string)
			if !ok {
				return nil, false
			}
			var arr []string
			if err := json.Unmarshal([]byte(raw), &arr); err != nil || arr == nil || len(arr) > maxCategoryLinkIDs {
				return nil, false
			}
			for i := range arr {
				arr[i] = strings.TrimSpace(arr[i])
			}
			return &arr, true
		}
		name, ok := optStr("name")
		if !ok {
			return "failed", "bad name"
		}
		color, ok := optStr("color")
		if !ok {
			return "failed", "bad color"
		}
		groupIDs, ok := optIDs("modifier_group_ids")
		if !ok {
			return "failed", "bad modifier_group_ids"
		}
		stationIDs, ok := optIDs("station_ids")
		if !ok {
			return "failed", "bad station_ids"
		}
		if name == nil && color == nil && groupIDs == nil && stationIDs == nil {
			return "failed", "nothing to update"
		}
		msg, err = hooks.UpdateCategory(ctx, id, name, color, groupIDs, stationIDs)
	case "update_item_details":
		if hooks.UpdateItemDetails == nil {
			return "failed", "update_item_details is not supported on this till"
		}
		id := str("item_id")
		if id == "" {
			return "failed", "missing item_id"
		}
		// Presence-aware readers: str/num/fnum/strs above all return the
		// zero value when the key is absent, which can't distinguish
		// "absent" (leave untouched) from "present but empty/false" — the
		// whole point of this directive's partial-update contract. strp/
		// boolp instead return nil exactly when the key is missing from
		// the payload.
		strp := func(k string) *string {
			v, ok := d.Payload[k]
			if !ok {
				return nil
			}
			s, _ := v.(string)
			s = strings.TrimSpace(s)
			return &s
		}
		boolp := func(k string) *bool {
			v, ok := d.Payload[k]
			if !ok {
				return nil
			}
			switch t := v.(type) {
			case bool:
				return &t
			case string:
				b, err := strconv.ParseBool(strings.TrimSpace(t))
				if err != nil {
					return nil
				}
				return &b
			}
			return nil
		}
		msg, err = hooks.UpdateItemDetails(ctx, id, strp("sku"), strp("description"), strp("unit"), strp("color"), boolp("is_weighed"), boolp("stock_untracked"))
	case "set_quick_button_layout":
		if hooks.SetQuickButtonLayout == nil {
			return "failed", "set_quick_button_layout is not supported on this till"
		}
		barcodes := strs("barcodes")
		if len(barcodes) == 0 {
			return "failed", "missing barcodes"
		}
		msg, err = hooks.SetQuickButtonLayout(ctx, barcodes)
	case "upsert_modifier_group":
		if hooks.UpsertModifierGroup == nil {
			return "failed", "upsert_modifier_group is not supported on this till"
		}
		// item_id is optional (ADR-0101, ut-docs#2399): blank means a
		// shop-wide group with no assignment; the hook validates a
		// non-blank one against the till's own items.
		id := str("item_id")
		name := str("name")
		if name == "" {
			return "failed", "missing name"
		}
		required, _ := d.Payload["required"].(bool)
		minSelect, minOK := num("min_select")
		maxSelect, maxOK := num("max_select")
		if !minOK || !maxOK {
			return "failed", "missing or invalid min_select/max_select"
		}
		options, oerr := modifierGroupOptions(d.Payload["options"])
		if oerr != nil {
			return "failed", oerr.Error()
		}
		msg, err = hooks.UpsertModifierGroup(ctx, id, name, required, int(minSelect), int(maxSelect), options)
	case "save_item":
		if hooks.SaveItem == nil {
			return "failed", "save_item is not supported on this till"
		}
		p, bad := decodeSaveItem(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveItem(ctx, p)
	case "set_net_quantity":
		// ut-docs#3402 (§3.12): the same repository path, audit row
		// (cloud_item_saved) and idempotency as save_item — no own hook.
		if hooks.SaveItem == nil {
			return "failed", "set_net_quantity is not supported on this till"
		}
		p, bad := decodeSetNetQuantity(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveItem(ctx, p)
	case "save_category":
		if hooks.SaveCategory == nil {
			return "failed", "save_category is not supported on this till"
		}
		p, bad := decodeSaveCategory(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveCategory(ctx, p)
	case "set_category_order":
		if hooks.SetCategoryOrder == nil {
			return "failed", "set_category_order is not supported on this till"
		}
		ids, bad := decodeCategoryOrder(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SetCategoryOrder(ctx, ids)
	case "set_category_item_order":
		if hooks.SetCategoryItemOrder == nil {
			return "failed", "set_category_item_order is not supported on this till"
		}
		cat, ids, bad := decodeCategoryItemOrder(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SetCategoryItemOrder(ctx, cat, ids)
	case "set_catalog_image":
		if hooks.SetCatalogImage == nil {
			return "failed", "set_catalog_image is not supported on this till"
		}
		img, bad := decodeCatalogImage(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		if !img.Clear {
			fetchOne := func(ctx context.Context, sum string) ([]byte, error) {
				if hooks.fetchCatalogImage == nil {
					return nil, errors.New("this till cannot download images right now; save the image again to retry")
				}
				return hooks.fetchCatalogImage(ctx, sum)
			}
			sum := img.SHA256
			img.Fetch = func(ctx context.Context) ([]byte, error) { return fetchOne(ctx, sum) }
			for i := range img.Images {
				s := img.Images[i].SHA256
				img.Images[i].Fetch = func(ctx context.Context) ([]byte, error) { return fetchOne(ctx, s) }
			}
		}
		msg, err = hooks.SetCatalogImage(ctx, img)
		if errors.Is(err, ErrNotOnTillYet) {
			return statusNotYet, err.Error() // handleGenericDirective applies the grace
		}
	case "delete_category":
		if hooks.DeleteCategory == nil {
			return "failed", "delete_category is not supported on this till"
		}
		pl := payload(d.Payload)
		id := pl.id()
		if id == "" {
			return "failed", "missing id"
		}
		target, ok := pl.optStr("move_items_to")
		if !ok {
			return "failed", "bad move_items_to"
		}
		move := ""
		if target != nil {
			move = *target
		}
		msg, err = hooks.DeleteCategory(ctx, id, move)
	case "delete_item":
		if hooks.DeleteItem == nil {
			return "failed", "delete_item is not supported on this till"
		}
		id := payload(d.Payload).id()
		if id == "" {
			return "failed", "missing id"
		}
		msg, err = hooks.DeleteItem(ctx, id)
	case "save_modifier_group":
		if hooks.SaveModifierGroup == nil {
			return "failed", "save_modifier_group is not supported on this till"
		}
		p, bad := decodeSaveModifierGroup(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveModifierGroup(ctx, p)
	case "delete_modifier_group":
		if hooks.DeleteModifierGroup == nil {
			return "failed", "delete_modifier_group is not supported on this till"
		}
		id := payload(d.Payload).id()
		if id == "" {
			return "failed", "missing id"
		}
		if only, _ := d.Payload["only_unused"].(bool); only {
			if hooks.ModifierGroupUnused == nil {
				return "failed", "only_unused is not supported on this till"
			}
			err = hooks.ModifierGroupUnused(ctx, id)
		}
		if err == nil {
			msg, err = hooks.DeleteModifierGroup(ctx, id)
		}
	case "save_option_set":
		if hooks.SaveOptionSet == nil {
			return "failed", "save_option_set is not supported on this till"
		}
		p, bad := decodeSaveOptionSet(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveOptionSet(ctx, p)
	case "delete_option_set":
		if hooks.DeleteOptionSet == nil {
			return "failed", "delete_option_set is not supported on this till"
		}
		id := payload(d.Payload).id()
		if id == "" {
			return "failed", "missing id"
		}
		msg, err = hooks.DeleteOptionSet(ctx, id)
	case "save_item_variant":
		if hooks.SaveItemVariant == nil {
			return "failed", "save_item_variant is not supported on this till"
		}
		p, bad := decodeSaveItemVariant(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SaveItemVariant(ctx, p)
	case "apply_item_option_sets":
		if hooks.ApplyItemOptionSets == nil {
			return "failed", "apply_item_option_sets is not supported on this till"
		}
		p, bad := decodeApplyItemOptionSets(payload(d.Payload))
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.ApplyItemOptionSets(ctx, p)
	case "save_user", "set_user_pin", "deactivate_user":
		hook := map[string]func(context.Context, UserDirective) (string, error){
			"save_user": hooks.SaveUser, "set_user_pin": hooks.SetUserPIN, "deactivate_user": hooks.DeactivateUser,
		}[d.Type]
		if hook == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		u, bad := decodeUserDirective(d)
		if bad != "" {
			return "failed", bad
		}
		if msg, err = hook(ctx, u); errors.Is(err, ErrUserDirectiveRetry) {
			return statusRetry, err.Error()
		}
	case "set_plugin_secret":
		if hooks.SetPluginSecret == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		sd, bad := decodePluginSecret(d)
		if bad != "" {
			return "failed", bad
		}
		if msg, err = hooks.SetPluginSecret(ctx, sd); errors.Is(err, ErrPluginSecretRetry) {
			return statusRetry, err.Error()
		}
	case "save_promotion":
		if hooks.SavePromotion == nil {
			return "failed", "save_promotion is not supported on this till"
		}
		pd, bad := decodeSavePromotion(d)
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.SavePromotion(ctx, pd)
	case "delete_promotion":
		if hooks.DeletePromotion == nil {
			return "failed", "delete_promotion is not supported on this till"
		}
		code, bad := decodeDeletePromotion(d)
		if bad != "" {
			return "failed", bad
		}
		msg, err = hooks.DeletePromotion(ctx, code)
	case "save_role", "delete_role":
		hook := hooks.SaveRole
		if d.Type == "delete_role" {
			hook = hooks.DeleteRole
		}
		if hook == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		r, bad := decodeRoleDirective(d)
		if bad != "" {
			return "failed", bad
		}
		msg, err = hook(ctx, r)
	case "channel_order", "channel_order_update":
		// ADR-0169 §9 (ut-docs#4768): main till only (mainTillOnlyTypes).
		if hooks.ApplyChannelOrder == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		o, bad := decodeChannelOrder(d)
		if bad != "" {
			return "failed", bad
		}
		// Decode refusals above are final. Anything the hook fails on (db
		// busy, no stock location yet, a cancelled context) is the till's
		// state, not the payload's: leave the directive pending so the next
		// delivery retries it (sales-channel-v1.md §5.1).
		if msg, err = hooks.ApplyChannelOrder(ctx, o); err != nil {
			return statusRetry, err.Error()
		}
	case "plugin_event":
		// ADR-0121 section 9 (ut-docs#3162): main till only (mainTillOnlyTypes).
		if hooks.DeliverPluginEvent == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		ev, ok := decodePluginEvent(d)
		if !ok {
			return "failed", pluginEventInvalid
		}
		msg, err = hooks.DeliverPluginEvent(ctx, ev)
		switch {
		case errors.Is(err, ErrPluginEventRetry):
			return statusRetry, err.Error()
		case errors.Is(err, ErrPluginEventNotReady):
			// Bounded per directive id: resolvePluginEventTries.
			return statusNotReady, err.Error()
		}
	case typePerTillValue:
		if hooks.SetPerTillValue == nil {
			return "failed", d.Type + " is not supported on this till"
		}
		in, ok := decodePerTill(d, "setting_key")
		if !ok {
			return "failed", "open_failed"
		}
		if msg, err = hooks.SetPerTillValue(ctx, in); errors.Is(err, ErrPluginSecretRetry) {
			return statusRetry, err.Error()
		}
	default:
		if shopSetupTypes[d.Type] {
			return applyShopSetup(ctx, d, hooks)
		}
		return "failed", "unknown directive type " + d.Type
	}
	if err != nil {
		// Every kind of change: the key of the refusal rides the result (ut-docs#8918).
		noteReason(ctx, err)
		return "failed", err.Error()
	}
	if msg == "" {
		msg = "done"
	}
	return "applied", msg
}

// modifierGroupOptions decodes the upsert_modifier_group directive's
// "options" payload field — a JSON-encoded array of {name,
// price_delta_minor} objects riding inside one string field, the same
// "JSON array inside a string field" shape "barcodes" uses (see strs'
// own doc comment above), just decoded into structs rather than strings.
// A missing or blank field decodes as no options at all (nil, nil) rather
// than an error — a group may be created with zero options, mirroring
// data.ModifierRepo.CreateGroup's own rule (see UpsertModifierGroup's own
// doc comment) — but a NON-blank field that fails to decode is a real
// error, surfaced as the directive's failure message. Names are trimmed;
// the cloud side already validated and trimmed them before queuing, but
// this till does not trust that — same "validate all external input" rule
// every other hook here follows.
func modifierGroupOptions(raw any) ([]ModifierGroupOption, error) {
	s, _ := raw.(string)
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var decoded []struct {
		Name            string `json:"name"`
		PriceDeltaMinor int64  `json:"price_delta_minor"`
	}
	if err := json.Unmarshal([]byte(s), &decoded); err != nil {
		return nil, fmt.Errorf("invalid options: %w", err)
	}
	out := make([]ModifierGroupOption, 0, len(decoded))
	for _, o := range decoded {
		out = append(out, ModifierGroupOption{Name: strings.TrimSpace(o.Name), PriceDeltaMinor: o.PriceDeltaMinor})
	}
	return out, nil
}

// LANAddressKey is the device-report key carrying a main till's LAN
// host:port (ut-docs#2774), for a replica's cloud-assisted re-discovery
// (discovery.CloudLookupPath). Contributed through Hooks.DeviceExtra;
// buildSyncRequest keeps it only on a role "primary" report.
const LANAddressKey = "lan_address"

// minimalKeysV2 is the allow-list of a minimal device report (ut-docs#6613,
// ADR-0200) under checkin-notice-v2: the facts that notice lists, and nothing
// else. The change `events` are attached later by attachChangeEvents. A
// golden test pins this list (approval_kid is an opaque key id the cloud
// needs to keep a pinned approval key from being cancelled, not shop data);
// adding a key means a notice review and a NoticeVersion bump.
//
// usage_facts_stopped (ut-docs#7740) is a flag about the shop's choice, not
// shop data: present (true) only while "Send usage facts" is off.
var minimalKeysV2 = []string{"device_id", "version", "platform", "channel", "country", "locale", "approval_kid", usageFactsStoppedField}

// usageFactsStoppedField is the device-report marker of a shop that switched
// "Send usage facts" off (ut-docs#7740): true while stopped, never sent as
// false. The cloud answers usage_facts_stopped_ack in the sync data.
const usageFactsStoppedField = "usage_facts_stopped"

// minimalKeysV3 is the allow-list under checkin-notice-v3 (ADR-0238 d1, d4):
// v2 plus the till's role (the cloud adopts a name only from a reported main
// till), its name, the shop name, the city and the shop_details block.
var minimalKeysV3 = append(append([]string(nil), minimalKeysV2...), "role", "name", "store_name", "city", shopDetailsField)

// shopDetailsField is the device-report key of the tier-2 block (ADR-0238 d2,
// shopdetails.Report).
const shopDetailsField = "shop_details"

// minimalDeviceReport copies only the allow-listed keys of device (V4 once
// checkin-notice-v4 was shown, V3 after v3, else V2); "health" is cut to
// uptime_min (when the till last started).
func minimalDeviceReport(device map[string]any, level noticeLevel) map[string]any {
	keys := minimalKeysV2
	switch level {
	case noticeV4:
		keys = minimalKeysV4
	case noticeV3:
		keys = minimalKeysV3
	}
	out := make(map[string]any, len(keys)+1)
	for _, k := range keys {
		if v, ok := device[k]; ok {
			out[k] = v
		}
	}
	if h, ok := device["health"].(map[string]any); ok {
		if up, ok := h["uptime_min"]; ok {
			out["health"] = map[string]any{"uptime_min": up}
		}
	}
	return out
}

// syncRequest is the /v1/stores/sync body before it is sent: built every
// tick (the check-in hashes its device part), sent only when the check-in
// says so.
type syncRequest struct {
	storeID string
	devices []map[string]any
	hasStop bool // a diagnostics stop report rides the device record
	// stopMarked / stopStamp: the report carries the usage_facts_stopped
	// marker, and the registration.stopped_at stamp it was built under
	// (ut-docs#7740); the cloud's ack clears the pending stop only for it.
	stopMarked bool
	stopStamp  string
	// notices is the optional ADR-0176 request object (nil = feature off) and
	// onNotices receives the response's raw notices block when it has one.
	notices   map[string]any
	onNotices func(json.RawMessage)
	// stateSalt is Hooks.StateSalt's answer for this build: part of the
	// state hash, never marshalled (ut-docs#7617).
	stateSalt []byte
}

// buildSyncRequest assembles this device's report for the sync POST.
func buildSyncRequest(ctx context.Context, cfg *config.Config, settings *data.SettingsRepo, hooks Hooks) syncRequest {
	get := func(k string) string {
		v, _, _ := settings.Get(ctx, k)
		return v
	}
	name := enroll.DeviceName(ctx, settings)
	// realName: the operator named this till. The "Till" fallback below keeps
	// the full report's long-standing shape but is never sent as a real name
	// in a minimal report (ADR-0238).
	realName := name != ""
	if name == "" {
		name = "Till"
	}
	isReplica := strings.TrimSpace(get("sync.primary_url")) != ""
	role := "primary"
	if isReplica {
		role = "replica"
	}
	if strings.TrimSpace(get("display.mode")) == "backoffice" {
		role = "backoffice"
	}
	// started_at: wall clock minus the monotonic uptime, so a Pi that
	// corrects its clock after boot (no RTC) still reports the right start.
	// It may move by a second between reports; neither side hashes it.
	up := time.Since(started)
	health := map[string]any{
		"uptime_min": int(up.Minutes()),
		"started_at": startedAt(time.Now(), up),
	}
	if fi, err := os.Stat(cfg.DBPath); err == nil {
		health["db_mb"] = fi.Size() / (1 << 20)
	}

	device := map[string]any{
		"device_id": enroll.CurrentStatus().DeviceID,
		"name":      name,
		"version":   buildinfo.Version,
		"platform":  runtime.GOOS + "/" + runtime.GOARCH,
		// The release channel the notice lists (checkin-notice-v2): the
		// build-time install channel of ADR-0194 (sideload/play/appstore/
		// direct), a build constant, never shop data. Set here, before
		// DeviceExtra, so a hook value cannot override it.
		"channel": string(buildinfo.CurrentChannel()),
		"role":    role,
		"health":  health,
	}
	// The cloud merges/retires this machine's older device rows by it
	// (ut-docs#2802), and a main till's row needs one too (ut-docs#3307):
	// sync.till_id when joined, else the cloud id kept at promotion, else this
	// machine's own LAN id. That last tier may mint — the same
	// lan_discovery.till_id this machine already advertises, through the same
	// race-safe GetOrCreate in discovery.TillID. Best-effort: a failed read
	// leaves till_id off this heartbeat, never the heartbeat itself.
	if tid, err := discovery.ReportedTillID(ctx, settings); err != nil {
		logging.L().Warnf("cloudsync: resolve till id: %v", err)
	} else if tid = strings.TrimSpace(tid); tid != "" {
		device["till_id"] = tid
	}
	// ADR-0198 Amendment 2026-11-23: a joined till tells the cloud its own
	// role (additional | satellite) so the cloud can confirm or narrow its
	// credential; the cloud never trusts the issuing path for it. A main
	// or standalone till, and a till whose role is not recorded, omit it (the
	// cloud then keeps the credential unconfirmed: fail closed).
	// ut-docs#8614, ADR-0251 sections 2 and 7: kiosk is a mode, not a role.
	// The role never changes with display.mode; the mode rides in its own
	// field (self_order, ADR-0142 D5, from DeviceExtra), and the cloud holds
	// back payment ops from an additional till while that says kiosk.
	if isReplica {
		if tr := joinedTillRole(get("sync.till_role")); tr != "" {
			device["till_role"] = tr
		}
	}
	// Food safety (ut-docs#8365): the cloud shows allergens only while the main
	// till says the cloud holds its current catalogue.
	if !isReplica {
		device["catalog_in_sync"] = catalogInSync()
	}
	if hooks.DeviceExtra != nil {
		for k, v := range hooks.DeviceExtra(ctx) {
			if _, taken := device[k]; !taken {
				device[k] = v
			}
		}
	}
	var salt []byte
	if hooks.StateSalt != nil {
		salt = hooks.StateSalt(ctx)
	}
	// ADR-0200, amended by ADR-0238: a till whose cloud identity was made by
	// the automatic register, and that is still unpaid, sends the minimal
	// report: the versioned allow-list (minimalKeysV3 once notice v3 was
	// shown, which includes the names and city; V2 before). A paid till, or
	// one the operator claimed or paired (which clears the mark), sends the
	// full report.
	// ut-docs#6613/#6618: such a till (and an auto-registered one whose shop
	// switched off "Send usage facts", whatever opened the check-in window) sends an
	// ALLOW-LIST, never "everything the pages hook knows": the notice says
	// no staff, settings, items or LAN address leave the till. Applied after
	// the isReplica/diagnostics steps below so nothing later can add a key.
	stopped := enroll.Stopped(ctx, settings)
	paid := syncAllowedFn(ctx, settings)
	// ut-docs#7740 H1: a stopped, unpaid till with an objection pending (the
	// stop, or a tier-2 withdrawal behind an acked stop) sends the allow-list
	// whether or not the register was automatic: that check-in exists only to
	// deliver the objection, and carries no names.
	minimal := (enroll.AutoRegistered(ctx, settings) && (!paid || stopped)) ||
		(stopped && !paid && objectionPending(ctx, settings))
	// ADR-0238 d4 (legal #7716 H1/H3): no shop name, till name, city or shop
	// detail leaves the till in ANY report type, the full report of a claimed
	// or paid till included, before checkin-notice-v3 was shown. A v2 till
	// keeps sending exactly what v2 listed.
	v3 := enroll.NoticeShown(ctx, settings)
	if !v3 {
		for _, k := range []string{"name", "store_name", "city", shopDetailsField} {
			delete(device, k)
		}
		// The shop name also rides the till_settings block (a read-only
		// registry key): copied without it, never mutated in place.
		if ts, ok := device["till_settings"].(map[string]string); ok {
			if _, has := ts["store.name"]; has {
				cp := make(map[string]string, len(ts))
				for k, v := range ts {
					if k != "store.name" {
						cp[k] = v
					}
				}
				device["till_settings"] = cp
			}
		}
	}
	// ADR-0238 d5: "Send usage facts" off stops the city and the shared
	// details on every report; a pending withdrawal still goes out (the
	// shop's objection must reach the cloud). A claimed shop's names stay on
	// its full report (its cloud features need them); the minimal report
	// drops them below.
	stopStamp := ""
	if stopped {
		device[usageFactsStoppedField] = true
		stopStamp = strings.TrimSpace(get(enroll.KeyStoppedAt))
		delete(device, "city")
		if b, ok := device[shopDetailsField].(map[string]any); ok {
			if kept := shopdetails.StripValues(b); kept != nil {
				device[shopDetailsField] = kept
			} else {
				delete(device, shopDetailsField)
			}
		} else {
			delete(device, shopDetailsField)
		}
	}
	// ut-docs#2774: only a main till (no sync.primary_url — ADR-0011's single
	// source of truth, same rule as discovery.RoleCheckFromSettings) tells
	// the cloud where it is on the LAN. Gated on isReplica, not the reported
	// "role" string: display.mode=="backoffice" overwrites role to
	// "backoffice" even for a till that has no primary_url and so IS the
	// actual main till on the LAN (ut-docs#2774 code review) — such a till
	// must still report, or its replicas get no cloud-assisted lookup. A
	// till that is both an actual replica (primary_url set) and in
	// backoffice display mode must still never report (it is not the
	// source of truth, whatever it's labelled for the cloud UI).
	addNoticeRead(ctx, device, settings, noticeLevelOf(ctx, settings), stopped, isReplica)
	if isReplica {
		delete(device, LANAddressKey)
		// ADR-0159 §1 (ut-docs#4337): same rule for the guest tables —
		// absent on a replica's report, so the cloud keeps the main till's.
		delete(device, GuestTablesKey)
		delete(device, OnlineOrdersField)
	}
	// A LOCAL diagnostic-mode stop (ADR-0092 §1, ut-docs#2169) is reported
	// best-effort here — on the device record of the very next heartbeat,
	// no dedicated round trip, no blocking wait — and the marker clears
	// once this push succeeds. Known gap, stated plainly: ut-cloud's sync
	// handler decodes the device record into a typed struct today and has
	// no dedicated stop endpoint (part (b) built activate/batch/revoke
	// only), so the cloud does not yet CONSUME this field; the wire shape
	// is in place for the cloud-side follow-up, and until then a stopped
	// session stays "active" on the cloud until staff revoke it — exactly
	// the bounded lag §1 names, closed for upload purposes by the cloud's
	// own "reject any batch for a non-active session" check.
	stopReport, hasStop := diagnostics.StopReport(ctx, settings)
	if hasStop && !minimal {
		device["diagnostics"] = stopReport
	} else {
		hasStop = false // not sent, so its marker must not clear
	}
	if minimal {
		if !realName {
			delete(device, "name")
		}
		device = minimalDeviceReport(device, noticeLevelOf(ctx, settings))
		if stopped {
			delete(device, "name")
			delete(device, "store_name")
		}
	}
	return syncRequest{
		storeID:   enroll.Effective(cfg).Marketplace.StoreID,
		devices:   []map[string]any{device},
		hasStop:   hasStop,
		stateSalt: salt,

		stopMarked: stopped,
		stopStamp:  stopStamp,
	}
}

// startedAt is the RFC 3339 UTC start time, to the second: now minus the
// monotonic uptime.
func startedAt(now time.Time, uptime time.Duration) string {
	return now.Add(-uptime).UTC().Truncate(time.Second).Format(time.RFC3339)
}

// joinedTillRole is the role a joined till reports: its recorded
// sync.till_role when valid, else "". Never the display mode (ut-docs#8614).
func joinedTillRole(role string) string {
	if role = strings.TrimSpace(role); data.ValidTillRole(role) {
		return role
	}
	return ""
}

// pushSync sends the device report and returns the store's pending
// directives.
func pushSync(ctx context.Context, cfg *config.Config, settings *data.SettingsRepo, req syncRequest) ([]directive, error) {
	pl := map[string]any{
		"store_id": req.storeID,
		"devices":  req.devices,
	}
	if req.notices != nil {
		pl["notices"] = req.notices
	}
	payload, _ := json.Marshal(pl)
	body, err := postBody(ctx, cfg, "/v1/stores/sync", payload)
	if err != nil {
		if _, ok := planRequired(err); ok {
			// ut-docs#3651: an unpaid till still on the legacy shared token
			// gets its ADR-0116 D4 credential inside the 402 too, so the
			// legacy token's retirement can't strand it on 401
			// token_retired. Same rules as a 200's; the tick still fails
			// with the 402 below.
			applyPlanRequiredCredential(ctx, settings, body)
			// ut-docs#5127: a till-born shop is usually unpaid, so the
			// moves waiting for this till ride the 402 as well.
			applySyncMoves(body)
			applyUsageFactsStopAck(ctx, settings, req, body)
			// ut-docs#7738: the cloud's answer to this POST's shop_details.
			recordShopDetailsAnswer(ctx, settings, req, planRequiredShopDetails(body), time.Now())
		}
		cachePlanRequired(ctx, settings, err)
		return nil, err
	}
	if req.hasStop {
		if cerr := diagnostics.ClearStopReport(ctx, settings); cerr != nil {
			logging.L().Warnf("cloudsync: diagnostics stop report delivered but marker not cleared: %v", cerr)
		}
	}
	var resp struct {
		Data struct {
			Directives []directive `json:"directives"`
			// Entitlement is ADR-0060 §3's optional current-value block. Kept
			// raw so a malformed block can never fail the decode of the
			// directives riding beside it.
			Entitlement json.RawMessage `json:"entitlement"`
			// DeviceID + DeviceToken: ADR-0116 D4's one-time rotation of a
			// legacy-token till onto its own credential (ut-docs#2769).
			// DeviceToken is a secret: never log it or this struct.
			DeviceID    string `json:"device_id"`
			DeviceToken string `json:"device_token"`
			// ServerTime: the cloud's clock (RFC 3339), for stock count
			// mode's clock conversion (ut-docs#4749). Optional.
			ServerTime string `json:"server_time"`
			// Notices is ADR-0176's optional block; raw so a malformed one
			// can never fail the decode of the directives beside it.
			Notices json.RawMessage `json:"notices"`
			// ShopDetails is the optional answer to this POST's shop_details
			// block (ut-docs#7738); raw, so a malformed one never fails the
			// decode of the directives beside it.
			ShopDetails json.RawMessage `json:"shop_details"`
			// OnlineOrdersLimited: the shop's limit of website orders is
			// reached; new ones are refused for now (ut-docs#8787).
			OnlineOrdersLimited bool `json:"online_orders_limited"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("cloudsync: decode sync response: %w", err)
	}
	limited := ""
	if resp.Data.OnlineOrdersLimited {
		limited = time.Now().UTC().Format(time.RFC3339)
	}
	if cur, _, _ := settings.Get(ctx, OnlineOrdersLimitedKey); cur == limited {
		// unchanged: no write on every check-in
	} else if err := settings.Set(ctx, OnlineOrdersLimitedKey, limited); err != nil {
		logging.L().Warnf("cloudsync: keep the website order limit sign: %v", err)
	}
	if req.onNotices != nil && len(resp.Data.Notices) > 0 && string(resp.Data.Notices) != "null" {
		req.onNotices(resp.Data.Notices)
	}
	cacheEntitlement(ctx, settings, resp.Data.Entitlement, time.Now())
	recordShopDetailsAnswer(ctx, settings, req, resp.Data.ShopDetails, time.Now())
	if st, err := time.Parse(time.RFC3339, resp.Data.ServerTime); err == nil {
		received := time.Now()
		for i := range resp.Data.Directives {
			resp.Data.Directives[i].ServerTime = st
			resp.Data.Directives[i].ReceivedAt = received
		}
	}
	// Kept only for this till's own device id and only when the environment
	// doesn't pin the token; every cloud caller sends it from the next
	// request (enroll.Effective). Never fails the sync.
	enroll.ApplyRotatedCredential(ctx, settings, resp.Data.DeviceID, resp.Data.DeviceToken)
	applySyncMoves(body)
	applyUsageFactsStopAck(ctx, settings, req, body)
	return resp.Data.Directives, nil
}

// forceStopPostOnce says yes the first time it sees stamp in this process (the
// one POST forced over a 304 for that stop), no after.
func forceStopPostOnce(stamp string) bool {
	for {
		cur := stopForcedStamp.Load()
		if cur != nil && *cur == stamp {
			return false
		}
		if stopForcedStamp.CompareAndSwap(cur, &stamp) {
			return true
		}
	}
}

// answeredByCloud is whether err came with an HTTP answer (any status), as
// opposed to a transport failure.
func answeredByCloud(err error) bool {
	var se *statusError
	return errors.As(err, &se)
}

// applyUsageFactsStopAck records the cloud's acknowledgement of the shop's
// "Send usage facts" stop (ut-docs#7740). The 402 is written before the
// cloud's side effects, so only the explicit data.usage_facts_stopped_ack
// counts, on a 200 or a 402. It clears the pending stop only when this POST
// carried the marker and the till is still stopped under the same stamp (a
// resume and re-stop during the POST stays pending). An older cloud never
// sends the field: nothing is written. A failed write retries next time.
func applyUsageFactsStopAck(ctx context.Context, settings *data.SettingsRepo, req syncRequest, body []byte) {
	if !req.stopMarked {
		return
	}
	var env struct {
		Data struct {
			Ack bool `json:"usage_facts_stopped_ack"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || !env.Data.Ack {
		return
	}
	if !enroll.Stopped(ctx, settings) {
		return
	}
	if v, _, err := settings.Get(ctx, enroll.KeyStoppedAt); err != nil || strings.TrimSpace(v) != req.stopStamp {
		return
	}
	if err := settings.Set(ctx, enroll.KeyLastStopAck, "acked:"+req.stopStamp); err != nil {
		logging.L().Debugf("cloudsync: usage facts stop ack not recorded: %v", err)
	}
}

// objectionPending is true while the shop's objection (the usage-facts stop,
// or a withdrawal of the shared details) has not been acknowledged by the
// cloud: it earns a start-up check-in and a full POST even for a stopped
// or unpaid till (ut-docs#7740; amends ADR-0200 d6 for this purpose only).
func objectionPending(ctx context.Context, settings *data.SettingsRepo) bool {
	if enroll.StopReportPending(ctx, settings) {
		return true
	}
	return withdrawalPending(ctx, settings)
}

// withdrawalPending is whether a tier-2 withdrawal of the shared shop details
// has not been acknowledged.
func withdrawalPending(ctx context.Context, settings *data.SettingsRepo) bool {
	return shopdetails.WithdrawPending(func(k string) string {
		v, _, err := settings.Get(ctx, k)
		if err != nil {
			return ""
		}
		return v
	})
}

// applySyncMoves hands a sync answer's pending_moves / ended_moves (the 200
// and the 402 plan_required, ut-docs#5127 CL-2b) to enroll, which keeps the
// moves waiting for this till's approval. Absent fields (the feature off, an
// older cloud) change nothing; a malformed body is ignored.
func applySyncMoves(body []byte) {
	var env struct {
		Data struct {
			PendingMoves json.RawMessage `json:"pending_moves"`
			EndedMoves   json.RawMessage `json:"ended_moves"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return
	}
	enroll.ApplySyncMoves(env.Data.PendingMoves, env.Data.EndedMoves)
}

// cacheEntitlement records the sync response's entitlement block in the
// settings KV (ADR-0060 §4, ut-docs#2547), including ADR-0117 §2's
// cloud_link tier/mode carried on the same block (ut-docs#2821) — a block
// that validates writes both entitlement.* and cloud.link_tier/
// cloud.link_mode in the one SetMany transaction below, via Block.Values; a
// block whose cloud_link field is empty/unset (older cloud, or a plan not
// yet on the realtime tier) normalises to "periodic" there, never an error
// (missing = periodic). Best-effort by design: an absent block (older
// cloud) touches nothing at all, cloud_link included; a malformed one is
// ignored whole and the previous cache kept; a write failure is logged.
// When the block moves the till from till mode into cloud or adopting, the
// same transaction marks the promoted fields the cloud never received, so
// the first pull cannot clear them (ut-docs#6243); a marking error rolls the
// whole cache write back and the next tick retries.
// None of it ever fails the sync tick or its directive handling.
func cacheEntitlement(ctx context.Context, settings *data.SettingsRepo, raw json.RawMessage, now time.Time) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var b entitlement.Block
	if err := json.Unmarshal(raw, &b); err != nil {
		logging.L().Warnf("cloudsync: ignoring malformed entitlement block (cache kept): %v", err)
		return
	}
	kv, err := b.Values(now)
	if err != nil {
		logging.L().Warnf("cloudsync: ignoring invalid entitlement block (cache kept): %v", err)
		return
	}
	renewalWatchMarkers(ctx, settings, kv, now)
	n, err := settings.SetManyMarkingCatalogModeEntry(ctx, kv)
	if err != nil {
		if errors.Is(err, data.ErrCatalogModeEntryMarks) {
			// Deterministic failures here repeat every tick and freeze the whole
			// entitlement cache, so surface it as a problem (heartbeat), not a log line.
			logging.L().WarnProblemf(problemKeyCatalogModeMarks, "cloudsync: entitlement cache not updated, catalogue mode entry marks failed (retrying each tick): %v", err)
			return
		}
		logging.L().Warnf("cloudsync: entitlement cache not updated (will retry next tick): %v", err)
		return
	}
	logging.ResolveProblems(problemKeyCatalogModeMarks)
	if n > 0 {
		logging.L().Infof("cloudsync: catalogue mode %s: marked %d row(s) the cloud has not received (promoted fields, item tags) for upload", kv[entitlement.KeyCatalogMaster], n)
	}
}

const problemKeyCatalogModeMarks = "cloudsync.catalog_mode_entry_marks"

// planRequiredEntitlement pulls data.entitlement out of a 402
// plan_required body (ut-docs#3624), raw like pushSync keeps a 200's, so
// cacheEntitlement validates it the same way. Bounded like
// parseCloudErrorEnvelope; nil when the body isn't the envelope or carries
// no block (an older cloud's 402, a proxy's page).
func planRequiredEntitlement(body []byte) json.RawMessage {
	if len(body) > cloudErrorMaxBytes {
		body = body[:cloudErrorMaxBytes]
	}
	var env struct {
		Data struct {
			Entitlement json.RawMessage `json:"entitlement"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return nil
	}
	return env.Data.Entitlement
}

// planRequiredShopDetails is planRequiredEntitlement's twin for the answer's
// data.shop_details (ut-docs#7738); nil when the body is not the envelope.
func planRequiredShopDetails(body []byte) json.RawMessage {
	if len(body) > cloudErrorMaxBytes {
		body = body[:cloudErrorMaxBytes]
	}
	var env struct {
		Data struct {
			ShopDetails json.RawMessage `json:"shop_details"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return nil
	}
	return env.Data.ShopDetails
}

// recordShopDetailsAnswer stores the cloud's answer to this POST's
// shop_details (ut-docs#7738, till-shop-details-v1 §Answer), only when the
// request carried the block (the main till; never a joined till, a stopped
// till without a withdrawal, or a report without one). The three keys bind
// the answer to the digest of the block it answers. Best-effort: a failed
// write is logged at debug and the next answer replaces it; never fails the
// tick.
func recordShopDetailsAnswer(ctx context.Context, settings *data.SettingsRepo, req syncRequest, raw json.RawMessage, now time.Time) {
	if settings == nil || len(req.devices) == 0 {
		return
	}
	block, ok := req.devices[0][shopDetailsField].(map[string]any)
	if !ok {
		return
	}
	sharing, _ := block["sharing"].(string)
	state, at := shopdetails.ClassifyAnswer(raw, sharing, now)
	kv := map[string]string{
		shopdetails.KeyCloudState:  state,
		shopdetails.KeyCloudAt:     at,
		shopdetails.KeyCloudReport: shopdetails.Digest(block),
	}
	kv, filled := shopDetailsProfileFromAnswer(ctx, settings, kv, raw, sharing, now)
	if err := settings.SetMany(ctx, kv); err != nil {
		logging.L().Debugf("cloudsync: shop details answer not recorded: %v", err)
		return
	}
	if filled > 0 {
		logging.L().Infof("cloudsync: %d empty shop detail field(s) filled from the cloud profile", filled)
	}
}

// shopDetailsProfileFromAnswer adds the cloud profile handling to the keys
// recordShopDetailsAnswer writes (ut-docs#7725, contract-shop-details-sync):
//   - sharing on and the answer carries cloud_profile: store it verbatim
//     (values, updated_at, rev) under shopdetails.KeyCloudProfile; an answer
//     without one leaves the stored copy alone;
//   - sharing off: the stored copy is deleted (a withdrawal is honoured);
//   - a paid shop (Local Plus and up) also takes the cloud's values into the
//     fields that are EMPTY on the till; a field the till has stays as it is
//     (the till wins), nothing is overwritten.
//
// It returns the keys to write and how many fields were filled.
func shopDetailsProfileFromAnswer(ctx context.Context, settings *data.SettingsRepo, kv map[string]string, raw json.RawMessage, sharing string, now time.Time) (map[string]string, int) {
	if sharing == shopdetails.SharingOff {
		kv[shopdetails.KeyCloudProfile] = ""
		return kv, 0
	}
	if sharing != shopdetails.SharingOn {
		return kv, 0
	}
	cp, ok := shopdetails.ParseAnswerProfile(raw)
	if !ok {
		return kv, 0
	}
	kv[shopdetails.KeyCloudProfile] = cp.Encode()
	if !entitlement.PlanAtLeast(entitlement.EffectivePlan(ctx, settings, now), entitlement.PlanLocalPlus) {
		return kv, 0
	}
	get := func(k string) string { v, _, _ := settings.Get(ctx, k); return v }
	fill := shopdetails.FillEmpty(get, cp)
	for k, v := range fill {
		kv[k] = v
	}
	return kv, len(fill)
}

// applyPlanRequiredCredential keeps ADR-0116 D4's one-time rotated
// credential (data.device_id + data.device_token) from the sync's 402
// plan_required body (ut-docs#3651) through enroll.ApplyRotatedCredential,
// with pushSync's 200 rules: only for this till's own device id, never over
// an env-pinned token, never failing the tick. Bounded like
// planRequiredEntitlement. A body without the fields (an older cloud's 402,
// a proxy's page) touches nothing — not even ApplyRotatedCredential's
// retry of an unsaved credential, which planUnpaidCheckin already runs
// before every unpaid POST. The token lives only in this function's
// locals: never logged, never on statusError.
func applyPlanRequiredCredential(ctx context.Context, settings *data.SettingsRepo, body []byte) {
	if settings == nil {
		return
	}
	if len(body) > cloudErrorMaxBytes {
		body = body[:cloudErrorMaxBytes]
	}
	var env struct {
		Data struct {
			DeviceID    string `json:"device_id"`
			DeviceToken string `json:"device_token"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || (env.Data.DeviceID == "" && env.Data.DeviceToken == "") {
		return
	}
	enroll.ApplyRotatedCredential(ctx, settings, env.Data.DeviceID, env.Data.DeviceToken)
}

// planRequired reports whether err is the cloud's 402 refusal of the
// check-in for a store without an active paid plan (ADR-0148 follow-up,
// ut-docs#3624). errors.As, so it survives wrapping.
func planRequired(err error) (*statusError, bool) {
	var se *statusError
	if errors.As(err, &se) && se.StatusCode == http.StatusPaymentRequired {
		return se, true
	}
	return nil, false
}

// cachePlanRequired caches a 402 plan_required's entitlement block exactly
// as a 200's would be (cacheEntitlement: validated, best-effort), so the
// refusal itself tells this till it is not on a paid plan and ADR-0148's
// gate stops the periodic check-in from the next tick. The tick still
// fails with the 402 when the refusal came from the sync itself (marked
// gatedRefusal once the gate is closed, so the scheduler keeps its normal
// cadence — ut-docs#4304; from a push, pushRefused, the tick succeeds),
// but quietly: logTickError does not report it as a problem and
// authTracker ignores it.
// Any other error: no-op.
func cachePlanRequired(ctx context.Context, settings *data.SettingsRepo, err error) {
	if se, ok := planRequired(err); ok && settings != nil {
		cacheEntitlement(ctx, settings, se.Entitlement, time.Now())
	}
}

// shopCurrencyAfterRefusal runs Hooks.ShopCurrency after a check-in's 402
// plan_required that carried an entitlement block: cachePlanRequired has
// cached it (a lapsed store's block names its currency too), so the cloud
// did answer and the till reconciles from that answer (ADR-0163 amendment
// 2026-10-16, ut-docs#4539). A block-less 402 cached nothing: no call.
func shopCurrencyAfterRefusal(ctx context.Context, hooks Hooks, err error) {
	se, ok := planRequired(err)
	if !ok || hooks.ShopCurrency == nil || len(se.Entitlement) == 0 || string(se.Entitlement) == "null" {
		return
	}
	hooks.ShopCurrency(ctx)
}

// pushRefused reports whether a snapshot / order-tracking push's err is a
// 402 plan_required and, if so, caches its entitlement block
// (cachePlanRequired) so this till's ADR-0148 gate closes now rather than
// on the next tick's sync 402 (ut-docs#4385). A cached block is handled
// like the sync path's refusal: the operator window closes and the
// start-up check-in is disarmed (amendment §4), and the Info line
// logTickError would have written explains why sync went quiet (Info
// stays out of the problems ring). The tick itself still succeeds: the
// 200 sync was this tick's contact.
func pushRefused(ctx context.Context, settings *data.SettingsRepo, err error, windowSeen int64) bool {
	se, ok := planRequired(err)
	if !ok {
		return false
	}
	cachePlanRequired(ctx, settings, err)
	if len(se.Entitlement) > 0 {
		closeOperatorWindow(windowSeen)
		disarmStartupCheckin()
		logging.L().Infof("cloudsync: cloud sync is part of the paid plans; this store is not on one (%s answered 402)", se.Path)
	}
	return true
}

// markGatedRefusal wraps a 402 plan_required in gatedRefusal when, with its
// block already cached (cachePlanRequired), this till's ADR-0148 gate is
// now closed: the next ticks are quiet, so the scheduler keeps the normal
// cadence for the local work that rides them (ut-docs#4304). Otherwise err
// is returned as is.
func markGatedRefusal(ctx context.Context, settings *data.SettingsRepo, err error) error {
	if _, ok := planRequired(err); ok && !syncAllowedFn(ctx, settings) {
		return &gatedRefusal{err: err}
	}
	return err
}

// snapshotSchema is the catalog snapshot's wire version (contract §3.7).
// The cloud's schema-2 ingest (16 MiB cap) must be live before a till
// release that sends it — the old 4 MiB cap would answer 413 forever.
const snapshotSchema = 2

// maxSnapshotItems mirrors the cloud's 20 000-item cap. Items are ordered
// active first, so a truncation drops inactive items first.
const maxSnapshotItems = 20000

type snapshotVariantRow struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	SKU        string   `json:"sku"`
	PriceMinor int64    `json:"price_minor"`
	Active     bool     `json:"active"`
	Barcodes   []string `json:"barcodes"`
	snapshotAllergens
}

// snapshotAllergens is an allergen declaration on the wire (ut-docs#8365).
// allergens: null = not declared, [] = a person declared none of the list,
// else the list; may_contain and dietary are null exactly when it is. All
// three keys are always present: a row without them is an older till's and
// the cloud keeps what it has. A variant's declaration is its own (what it
// adds to the item), never the item's copied down.
type snapshotAllergens struct {
	Allergens  []string `json:"allergens"`
	MayContain []string `json:"may_contain"`
	Dietary    []string `json:"dietary"`
}

func wireAllergens(d *allergens.Declaration) snapshotAllergens {
	if d == nil {
		return snapshotAllergens{}
	}
	return snapshotAllergens{Allergens: d.Allergens, MayContain: d.MayContain, Dietary: d.Dietary}
}

type snapshotItemRow struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	SKU            string `json:"sku"`
	PriceMinor     int64  `json:"price_minor"`
	CategoryID     string `json:"category_id"`
	Color          string `json:"color"`
	Active         bool   `json:"active"`
	IsWeighed      bool   `json:"is_weighed"`
	StockUntracked bool   `json:"stock_untracked"`
	// UnavailableUntil (ut-docs#1418): sold out until this time (RFC 3339),
	// left out when the item is on sale. Customer-facing pages read it.
	UnavailableUntil string `json:"unavailable_until,omitempty"`
	// AgeRestricted (ut-docs#3340/#3395) lets my.'s catalog views see (and,
	// in a future change, set) the staff-ID-check flag — read-only on this
	// side of the wire for now; the cloud's own ingest/display is separate
	// follow-up work, not this field's concern.
	AgeRestricted bool `json:"age_restricted"`
	// ItemType (ut-docs#4214): "standard" or "gift_voucher" — my. shows it,
	// and the cloud's customer-facing surfaces (online shop, digital menu)
	// leave gift voucher items out; save_item's item_type sets it.
	ItemType string `json:"item_type"`
	// TaxCodeID (ut-docs#2646): "" = none, the shop's default rate. Always
	// sent, so the cloud can tell none from an older till.
	TaxCodeID string   `json:"tax_code_id"`
	Qty       *float64 `json:"qty,omitempty"`
	// Barcode is the legacy primary barcode, kept for a schema-1 reader.
	Barcode                   string   `json:"barcode"`
	Barcodes                  []string `json:"barcodes"`
	ModifierGroupIDs          []string `json:"modifier_group_ids"`
	ModifierOptOutIDs         []string `json:"modifier_opt_out_ids"`
	EffectiveModifierGroupIDs []string `json:"effective_modifier_group_ids"`
	// OptionSetIDs (ut-docs#4163, contract §3.7) are the option sets the
	// item's range is generated from, axis order; [] for none.
	OptionSetIDs []string             `json:"option_set_ids"`
	Variants     []snapshotVariantRow `json:"variants"`
	// ImageSHA256 is the hex SHA-256 of the photo the till serves for this
	// item, "" for none or a built-in icon (contract §3.9 rule 5), so my.
	// can tell an image it set from one taken on the till.
	ImageSHA256 string `json:"image_sha256"`
	// Icon (ut-docs#3584) is the icon id the item shows, "" for none, a
	// photo or the generic tile — iconid.EffectiveIcon of its thumbnail
	// path and items.icon, the same read the category report uses
	// (ut-docs#2717), so my. draws and preselects what the till draws.
	Icon string `json:"icon"`
	// IconStored (ut-docs#6028) is the raw items.icon, "" for none — set
	// even while a photo hides it (Icon above is the displayed one), so my.'s
	// picker shows the icon actually stored; the item counterpart of the
	// categories report's icon_stored (ut-docs#3585). A lone library tile
	// reports its id in Icon and "" here, as for categories.
	IconStored string `json:"icon_stored"`
	// Tags (ut-docs#7870, ADR-0246) are the item's tags as display labels in
	// attach order: always an array from this build, [] for none. A pointer
	// so a failed read leaves the key out altogether: the cloud reads a row
	// without it (an older till, or this) as "no news, keep what you have",
	// never as "clear".
	Tags *[]string `json:"tags,omitempty"`
	// EverSold (ut-docs#3317) is true once the item or one of its variants
	// has a sale line here (live or archived). my. offers Delete only while
	// it is false; the cloud keeps it true once any till reported it.
	// Omitted when the till could not work it out, which the cloud reads as
	// "no news". Advisory only: delete_item re-checks on the till.
	EverSold *bool `json:"ever_sold,omitempty"`
	// NetQuantity (ut-docs#3504) is a pre-packed item's net content
	// (items.net_quantity_value/unit, ut-docs#3391), so my. can show and
	// edit it. Omitted when the item has none, or when the stored pair is
	// not a catalogtypes.ValidNetQuantity one — never half a pair.
	NetQuantity *snapshotNetQuantity `json:"net_quantity,omitempty"`
	// SellScreen (ut-docs#3015) is "hidden" or "removed" (from the quick
	// buttons; removed wins when both flags are set) so my. can show it.
	// Omitted when the item is on the sell screen — the same as an older
	// till that never sends it, which the cloud reads as visible.
	SellScreen string `json:"sell_screen,omitempty"`
	// TilePos (ut-docs#3105, contract §3.7) is the 0-based position of the
	// item's first sale-screen tile in the till's grid order (global; only
	// the relative order within a category matters to my.), so my. shows the
	// effective item order. Omitted for an item with no tile, and for every
	// item when the till could not work the positions out. A hidden item
	// keeps its slot, so it has a value.
	TilePos *int `json:"tile_pos,omitempty"`
	snapshotAllergens
}

// snapshotNetQuantity is an item's net quantity on the wire (ut-docs#3504):
// a positive whole Value in Unit "g", "ml" or "ea".
type snapshotNetQuantity struct {
	Value int64  `json:"value"`
	Unit  string `json:"unit"`
}

// snapshotStockLocationRow is one stock location in the catalog snapshot's
// additive stock_locations field (ut-docs#3383).
type snapshotStockLocationRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	IsActive bool   `json:"is_active"`
}

// snapshotRegisterRow is one register in the catalog snapshot's additive
// registers field (ut-docs#3642); LocationID is "" when unassigned.
type snapshotRegisterRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsActive   bool   `json:"is_active"`
	LocationID string `json:"location_id"`
}

// snapshotStockLevelRow is one real inventory row in the catalog snapshot's
// additive stock_levels field (ut-docs#3643): a variant row carries its
// parent ItemID and its own VariantID, an item row VariantID "".
type snapshotStockLevelRow struct {
	ItemID     string  `json:"item_id"`
	VariantID  string  `json:"variant_id"`
	LocationID string  `json:"location_id"`
	Qty        float64 `json:"qty"`
}

// maxSnapshotStockLevels is the cloud's own cap on stock_levels rows
// (ut-docs#3643); rows past it would only be dropped there.
const maxSnapshotStockLevels = 50000

// snapshotStockLevels turns ListStockLevels' rows into the snapshot's
// stock_levels: ordered by (item_id, variant_id, location_id) so the hashed
// payload does not churn on name ties, and capped at maxSnapshotStockLevels.
func snapshotStockLevels(levels []data.LowStockItem) []snapshotStockLevelRow {
	out := make([]snapshotStockLevelRow, 0, len(levels))
	for _, l := range levels {
		out = append(out, snapshotStockLevelRow{ItemID: l.ItemID, VariantID: l.VariantID, LocationID: l.LocationID, Qty: l.CurrentQty})
	}
	sort.Slice(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if x.ItemID != y.ItemID {
			return x.ItemID < y.ItemID
		}
		if x.VariantID != y.VariantID {
			return x.VariantID < y.VariantID
		}
		return x.LocationID < y.LocationID
	})
	if len(out) > maxSnapshotStockLevels {
		logging.L().Warnf("cloudsync: %d stock level rows; the snapshot carries the first %d", len(out), maxSnapshotStockLevels)
		out = out[:maxSnapshotStockLevels]
	}
	return out
}

// pushSnapshotIfChanged uploads the catalog + on-hand stock when it differs
// from what the cloud already has (tracked via a content hash in settings).
// Schema 2 (contract §3.7): every item, inactive included, with its full
// barcode set, modifier links, the till's own resolved groups and its
// variants nested. tilePositions (nil allowed) fills each item's tile_pos
// (§3.7, ut-docs#3105).
func pushSnapshotIfChanged(ctx context.Context, cfg *config.Config, db *sql.DB, tilePositions func(context.Context) (map[string]int, error)) error {
	accepted, err := pushSnapshot(ctx, cfg, db, tilePositions)
	setCatalogInSync(accepted && err == nil)
	return err
}

// pushSnapshot reports whether the cloud holds this catalogue now.
func pushSnapshot(ctx context.Context, cfg *config.Config, db *sql.DB, tilePositions func(context.Context) (map[string]int, error)) (accepted bool, err error) {
	eff := enroll.Effective(cfg)
	m := eff.Marketplace

	items, err := data.NewCatalogRepo(db).CatalogSnapshotItems(ctx)
	if err != nil {
		return false, err
	}
	qty := map[string]float64{}
	levels, levelsErr := data.NewPOSRepo(db).ListStockLevels(ctx)
	if levelsErr == nil {
		for _, l := range levels {
			// ut-docs#2082: ListStockLevels ALSO returns a variant's own row
			// carrying its PARENT item's ItemID. Skip those, or a variant's
			// stock would fold into its parent's cloud qty (ADR-0043
			// Decision 3 forbids exactly this double-counting). Variants
			// carry no qty in the snapshot.
			if l.VariantID != "" {
				continue
			}
			qty[l.ItemID] += l.CurrentQty
		}
	}
	if len(items) > maxSnapshotItems {
		logging.L().Warnf("cloudsync: catalog has %d items; the snapshot carries the first %d (inactive items dropped first)", len(items), maxSnapshotItems)
		items = items[:maxSnapshotItems]
	}
	// Photos (§3.9 rule 5). A read error only costs the image field: the
	// rest of the snapshot is still worth sending.
	thumbs, err := data.NewCatalogRepo(db).ItemThumbnails(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: snapshot item thumbnails: %v", err)
		thumbs = nil
	}
	// ever_sold (ut-docs#3317). A read error only costs the field, as for
	// photos above: the cloud keeps what it had.
	sold, err := data.NewPOSRepo(db).EverSoldItemIDs(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: snapshot ever-sold items: %v", err)
		sold = nil
	}
	// tile_pos (ut-docs#3105): a read error only costs the field, as for
	// photos above -- never a half-filled one.
	var tilePos map[string]int
	if tilePositions != nil {
		var err error
		if tilePos, err = tilePositions(ctx); err != nil {
			logging.L().Warnf("cloudsync: snapshot tile positions: %v", err)
			tilePos = nil
		}
	}
	// tags (ut-docs#7870): a read error only costs the field, as for
	// photos above; the key is then left out, which the cloud reads as "keep".
	itemTags, tagsErr := data.NewCatalogRepo(db).ListItemTags(ctx)
	if tagsErr != nil {
		logging.L().Warnf("cloudsync: snapshot item tags: %v", tagsErr)
	}
	// Allergens (ut-docs#8365): unlike the fields above, a read error does
	// not keep the cloud's older value. It reports not declared: a value
	// nobody can confirm any more must not stay on a public menu.
	allergenRepo := data.NewAllergenRepo(db)
	itemAllergens, err := allergenRepo.All(ctx, data.AllergenItem)
	if err != nil {
		logging.L().Warnf("cloudsync: snapshot item allergens: %v", err)
	}
	variantAllergens, err := allergenRepo.All(ctx, data.AllergenVariant)
	if err != nil {
		logging.L().Warnf("cloudsync: snapshot variant allergens: %v", err)
	}
	rows := make([]snapshotItemRow, 0, len(items))
	for _, it := range items {
		row := snapshotItemRow{
			ID: it.ID, Name: it.Name, SKU: it.SKU, PriceMinor: it.PriceMinor,
			CategoryID: it.CategoryID, Color: it.Color, Active: it.Active,
			IsWeighed: it.IsWeighed, StockUntracked: it.StockUntracked,
			AgeRestricted: it.AgeRestricted, ItemType: snapshotItemType(it.ItemType),
			Barcodes: it.Barcodes, ModifierGroupIDs: it.ModifierGroupIDs,
			ModifierOptOutIDs: it.ModifierOptOutIDs, EffectiveModifierGroupIDs: it.EffectiveModifierGroupIDs,
			OptionSetIDs: it.OptionSetIDs,
			Variants:     make([]snapshotVariantRow, 0, len(it.Variants)),
			ImageSHA256:  ServedImageSHA256(thumbs[it.ID]),
			Icon:         iconid.EffectiveIcon(thumbs[it.ID], it.Icon),
			IconStored:   it.Icon,
			SellScreen:   it.SellScreen,

			UnavailableUntil:  it.UnavailableUntil,
			TaxCodeID:         it.TaxCodeID,
			snapshotAllergens: wireAllergens(itemAllergens[it.ID]),
		}
		if len(it.Barcodes) > 0 {
			row.Barcode = it.Barcodes[0]
		}
		if tagsErr == nil {
			tags := itemTags[it.ID]
			if tags == nil {
				tags = []string{} // "tags": [], never null
			}
			row.Tags = &tags
		}
		if p, ok := tilePos[it.ID]; ok {
			row.TilePos = &p
		}
		if sold != nil {
			v := sold[it.ID]
			row.EverSold = &v
		}
		if !it.StockUntracked {
			q := qty[it.ID]
			row.Qty = &q
		}
		if it.NetQuantityValue != nil && it.NetQuantityUnit != nil && catalogtypes.ValidNetQuantity(it.NetQuantityValue, it.NetQuantityUnit) {
			row.NetQuantity = &snapshotNetQuantity{Value: *it.NetQuantityValue, Unit: *it.NetQuantityUnit}
		}
		for _, v := range it.Variants {
			row.Variants = append(row.Variants, snapshotVariantRow{
				ID: v.ID, Name: v.Name, SKU: v.SKU, PriceMinor: v.PriceMinor, Active: v.Active, Barcodes: v.Barcodes,
				snapshotAllergens: wireAllergens(variantAllergens[v.ID]),
			})
		}
		rows = append(rows, row)
	}
	body := map[string]any{"store_id": m.StoreID, "schema": snapshotSchema, "items": rows}
	// Stock locations (ut-docs#3383): every location, inactive included,
	// for my.'s stock locations node. Part of the hashed payload, so a
	// locations-only change pushes too. A read error leaves the field out
	// — the cloud then keeps what it had — rather than sending an empty
	// list that would read as "this shop has no locations".
	if locs, err := data.NewPOSRepo(db).ListStockLocationsForAdmin(ctx); err != nil {
		logging.L().Warnf("cloudsync: snapshot stock locations: %v", err)
	} else {
		out := make([]snapshotStockLocationRow, 0, len(locs))
		for _, l := range locs {
			out = append(out, snapshotStockLocationRow{ID: l.ID, Name: l.Name, IsActive: l.IsActive})
		}
		body["stock_locations"] = out
	}
	// Registers (ut-docs#3642): every register, inactive included, with the
	// stock location it takes stock from, for my.'s registers node. Same
	// rules as stock_locations: hashed, and a read error omits the field.
	if regs, err := data.NewPOSRepo(db).ListRegistersForAdmin(ctx); err != nil {
		logging.L().Warnf("cloudsync: snapshot registers: %v", err)
	} else {
		out := make([]snapshotRegisterRow, 0, len(regs))
		for _, r := range regs {
			row := snapshotRegisterRow{ID: r.ID, Name: r.Name, IsActive: r.IsActive}
			if r.LocationID != nil {
				row.LocationID = *r.LocationID
			}
			out = append(out, row)
		}
		body["registers"] = out
	}
	// Stock levels (ut-docs#3643): every real inventory row of an active,
	// stock-tracked item or variant, per location, for my.'s inventory
	// node — the same ListStockLevels read the items' summed qty comes
	// from. Same rules as stock_locations: hashed (a stock-only change
	// pushes), and a read error omits the field.
	if levelsErr != nil {
		logging.L().Warnf("cloudsync: snapshot stock levels: %v", levelsErr)
	} else {
		body["stock_levels"] = snapshotStockLevels(levels)
	}
	payload, _ := json.Marshal(body)

	sum := sha256.Sum256(payload)
	hash := hex.EncodeToString(sum[:])
	settings := data.NewSettingsRepo(db)
	if prev, _, _ := settings.Get(ctx, "cloudsync.snapshot_hash"); prev == hash {
		return true, nil // unchanged since the last successful push
	}
	// Size guard (review finding 3): over the cloud's 16 MiB schema-2 cap
	// the post would only be refused, so don't send it. Logged once at
	// warn level, which also puts it in the heartbeat's problems digest.
	if len(payload) > maxSnapshotBytes {
		if snapshotOversize() {
			logging.L().Warnf("cloudsync: catalog snapshot is too large to upload (%d bytes, limit %d); not sent until the catalog shrinks", len(payload), maxSnapshotBytes)
		}
		return false, nil
	}
	if snapshotInBackoff() {
		return false, nil // the cloud refused the last attempt; wait it out
	}
	if _, err := post(ctx, cfg, "/v1/stores/catalog-snapshot", payload); err != nil {
		var se *statusError
		if errors.As(err, &se) && rejectedRollup(se.StatusCode) {
			// The cloud refused the body itself (413 from an older cloud's
			// 4 MiB cap, 400/422…): the same bytes get the same answer, so
			// back off exponentially instead of re-uploading the whole
			// catalog every tick, and log each distinct refusal once.
			wait, first := snapshotRefused(fmt.Sprintf("status %d", se.StatusCode))
			if first {
				logging.L().Warnf("cloudsync: catalog snapshot refused by the cloud (%d, %d bytes); retrying with backoff, next in %s", se.StatusCode, len(payload), wait)
			}
			return false, nil
		}
		return false, err
	}
	snapshotSucceeded()
	logging.L().Infof("cloudsync: catalog snapshot pushed (schema %d, %d items, %d bytes)", snapshotSchema, len(rows), len(payload))
	// Accepted, even if the hash cannot be kept (it is then sent again).
	return true, settings.Set(ctx, "cloudsync.snapshot_hash", hash)
}

// orderTrackingMaxOrders is the cloud's limit for one push: it refuses a
// longer list whole. A variable only so a test can lower it.
var orderTrackingMaxOrders = 2000

// pushOrderTrackingIfChanged is the check-in's order-tracking push: the shop's
// currently visible orders (ADR-0070: token, receipt_no, display_no, status,
// status_updated_at, nothing else), the pay-at-counter orders still waiting
// for payment among them (ut-docs#4238), when they differ from what the cloud
// already has, tracked via a content hash in settings like
// pushSnapshotIfChanged. It reads every sale, so it also ages orders out and
// makes good whatever the quick calls (order_tracking_now.go) left undone.
func pushOrderTrackingIfChanged(ctx context.Context, cfg *config.Config, db *sql.DB) error {
	// One deadline for the whole step, the wait for a quick call's turn
	// included: a hanging cloud costs the check-in this long, not every
	// call's own timeout one after another (ut-docs#4238 review T4).
	ctx, cancel := context.WithTimeout(ctx, orderTrackingCheckinTimeout)
	defer cancel()
	return pushOrderTracking(ctx, cfg, db, false)
}

// postResult reports one directive outcome. resultData is the result's
// optional data object — only guest_order sends one (ADR-0159 §5:
// {display_no, total_minor, currency}); nil leaves the field off the wire,
// so every other type's result body is unchanged.
func postResult(ctx context.Context, cfg *config.Config, directiveID, status, msg string, resultData map[string]any) error {
	eff := enroll.Effective(cfg)
	body := map[string]any{
		"store_id":     eff.Marketplace.StoreID,
		"directive_id": directiveID,
		"status":       status,
		"message":      msg,
	}
	if resultData != nil {
		body["data"] = resultData
	}
	payload, _ := json.Marshal(body)
	_, err := post(ctx, cfg, "/v1/stores/directives/result", payload)
	return err
}

func post(ctx context.Context, cfg *config.Config, path string, payload []byte) ([]byte, error) {
	body, err := postBody(ctx, cfg, path, payload)
	if err != nil {
		// A non-200's body stays here: only pushSync reads a 402's
		// (ut-docs#3651's rotated credential), so no other endpoint can
		// ever apply one.
		return nil, err
	}
	return body, nil
}

// postBody is post that also hands back a non-200's body beside its
// *statusError — for pushSync alone, which reads the rotated credential a
// sync 402 plan_required may carry (ut-docs#3651). The body can hold a
// secret: it is never put on the error. Every other caller uses post.
func postBody(ctx context.Context, cfg *config.Config, path string, payload []byte) ([]byte, error) {
	eff := enroll.Effective(cfg)
	m := eff.Marketplace
	url := strings.TrimRight(m.EndpointURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.MerchantToken)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusOK {
		se := &statusError{
			Path:       path,
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			se.applyBody(buf.Bytes())
			noteRefusal(path, resp.StatusCode, se.Code, se.Reason)
			if path != syncPath {
				// The sync POST is the tick's own call: the tick reports it.
				reportRefusalFull("post "+path, resp.StatusCode, se.Code, se.Reason, se.Detail, se.Recover)
			}
		case http.StatusForbidden:
			code, _ := parseCloudErrorEnvelope(buf.Bytes())
			se.Code = code
			noteRefusal(path, resp.StatusCode, code, "")
		case http.StatusConflict:
			se.Code, _ = parseCloudErrorEnvelope(buf.Bytes())
		case http.StatusPaymentRequired:
			se.Entitlement = planRequiredEntitlement(buf.Bytes())
		}
		return buf.Bytes(), se
	}
	return buf.Bytes(), nil
}

// drainBody discards up to a bounded amount of an HTTP response body before
// its caller closes it (ut-docs#2588): Go's Transport only returns a
// connection to httpClient's idle pool once the body has been read to EOF
// (or drained far enough) before Close — a caller that inspects only the
// status code and closes right away forces a fresh connection on every
// following request to the same host. Bounded the same as
// decodeCloudError's own read (diagnostics.go): an error body is at most a
// few hundred bytes; never buffer an unbounded one from a misbehaving
// endpoint.
func drainBody(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, cloudErrorMaxBytes))
}

// statusError is post's non-200 failure. Its message is exactly the
// fmt.Errorf text post has always returned, so existing callers see no
// change; a caller that must branch on the code (the sales-aggregate
// upload's 402 subscription_inactive, ut-docs#2535) uses errors.As.
type statusError struct {
	Path       string
	StatusCode int
	// RetryAfter is the response's Retry-After header, parsed by
	// parseRetryAfter (0 when absent/invalid/past) — ut-docs#2588. Captured
	// for every non-200 status; Start's scheduler only ACTS on it for
	// 402/429/503 (see retryAfterHint), so a caller never has to guess whether
	// parsing was worth doing for this particular status.
	RetryAfter time.Duration
	// Code is the machine code from the {error:{code}} envelope (a 401's
	// ADR-0116 D6 device_revoked, token_retired or unauthorized; a 403's or
	// 409's, ut-docs#8072), "" when the body isn't the envelope. Decoded for
	// 401, 403 and 409 — every other status leaves it empty. Start's
	// scheduler counts consecutive 401s (schedule.go's authTracker).
	Code string
	// Entitlement is a 402 plan_required's ADR-0060 block, raw from the
	// body's data.entitlement (ADR-0148 follow-up, ut-docs#3624): the cloud
	// refuses sync and check-in for a store without an active paid plan
	// and says what the plan is, so the till caches it (cachePlanRequired)
	// and its own ADR-0148 gate takes over. Decoded for 402 only; empty for
	// every other status and when the body carries no block.
	Entitlement json.RawMessage
	// Replaced is a 401 device_revoked's data {reason: "replaced",
	// replaced_at, replaced_by} (ut-docs#5058, design C6): the owner
	// replaced this till as the shop's main till. nil for any other 401.
	Replaced *ReplacedSignal
	// Reason, Recover and Detail are a 401 device_revoked's data.reason,
	// data.recover and the display text of replaced_by / moved_to
	// (ADR-0222 §2.3); empty for any other answer.
	Reason, Detail string
	Recover        bool
}

func (e *statusError) Error() string {
	return fmt.Sprintf("cloudsync: %s returned %d", e.Path, e.StatusCode)
}

// parseRetryAfter parses a Retry-After header value (RFC 9110 §10.2.3):
// either a delta-seconds integer or an HTTP-date. now is the reference time
// an HTTP-date is measured against — injectable so tests don't depend on
// the wall clock. Anything that doesn't yield a positive future duration
// (empty, non-numeric garbage, a zero/negative delta, a date at or before
// now) returns 0 — "no hint", never an error: a caller simply falls back to
// its own backoff. Values past retryAfterClamp saturate at it, so a huge
// delta-seconds can't overflow time.Duration into a tiny wait.
func parseRetryAfter(h string, now time.Time) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if strings.Trim(h, "0123456789") == "" {
		// delta-seconds (digits only, per the RFC grammar). Saturate at
		// retryAfterClamp BEFORE multiplying: a huge value would overflow
		// time.Duration and wrap to a tiny or negative wait.
		secs, err := strconv.ParseInt(h, 10, 64)
		if err != nil || secs >= int64(retryAfterClamp/time.Second) {
			return retryAfterClamp
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := t.Sub(now); d > 0 {
			return min(d, retryAfterClamp)
		}
	}
	return 0
}

// logTickError logs a failed tick for Start. A warning lands in the
// problems ring (logging.Recent) that the back-office panel and the
// heartbeat's problems feed show; the cloud's 402 plan_required is not a
// problem but a plan the shop is on (ADR-0148 §5: no warning, no
// sync-error chip), so it is logged at INFO instead. After a 402 an
// unpaid till asks again only at its next trigger (amendment §4,
// ut-docs#3673); a lapsed or recently paid one also on the hourly renewal
// watch (amendment 2026-10-14, ut-docs#4285).
func logTickError(err error) {
	if err == nil {
		return
	}
	if se, ok := planRequired(err); ok {
		next := "at the next start-up or operator action, or within the hour if it lapsed in the last 90 days (renewal watch)"
		if se.Entitlement == nil && !gatedByRefusal(err) {
			// No block to cache: the till still believes it is paid and
			// keeps honouring Retry-After (ADR-0148 amendment §4).
			next = "in " + retryAfterHint(err).String()
		}
		logging.L().Infof("cloudsync: cloud sync is part of the paid plans; this store is not on one (%s answered 402); checking again %s", se.Path, next)
		return
	}
	logging.L().Warnf("cloudsync: tick failed (will retry): %v", err)
}

// Start runs the sync loop: first tick shortly after boot (give enrolment a
// moment), then every few minutes, jittered, with exponential backoff (full
// jitter, optionally raised by a Retry-After hint) after a run of failures
// (ut-docs#2588) — see schedule.go's scheduler for the delay math. Without
// this, a cloud outage or a shop opening (every till powering on within the
// same minute) had every till retrying on the exact same fixed grid,
// hitting the cloud in the same second. Ctx-cancelled with the server. The
// goroutine registers on wg so app.Run's shutdown drain can prove it exited
// before the database closes (same join shape as updates/alerts/enroll).
func Start(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks, wg *sync.WaitGroup) {
	// An unpaid till's start-up check-in (ADR-0148 amendment, ut-docs#3673)
	// is armed here, before the goroutine, for the first hour of this run.
	armStartupCheckin()
	// The renewal watch's first check-in is due an hour after Start: the
	// start-up check-in covers the boot (amendment 2026-10-14, ut-docs#4285).
	armRenewalWatch()
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("cloudsync.loop")
		defer wg.Done()
		sched := newSchedulerFn()
		first := time.NewTimer(sched.firstWait())
		defer first.Stop()
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-hooks.Kick:
		}
		for {
			// This check-in satisfies any kick already pending — one sent
			// during the backoff, or alongside the timer that just fired —
			// so it must not fire a second, redundant POST right after.
			// A kick that arrives while the check-in runs stays and runs
			// exactly one more (the nudge may postdate what this one read).
			select {
			case <-hooks.Kick:
			default:
			}
			err := syncRound(ctx, cfg, db, hooks)
			// No kicks while backing off. That includes the flat hourly
			// wait of an ADR-0116 D6 lock-out (schedule.go's authTracker); a
			// cloud nudge can't end it, the link itself is refused on a 401.
			// Exception (ADR-0148 §2, ut-docs#3615): a kick that arrives while
			// an operator check-in window is open is an operator action on
			// this till, and it ends the backoff or the lock-out wait —
			// otherwise an unpaid till whose window check-in failed once
			// would wait out the backoff, long past its window. "Pair with a
			// shop" (ut-docs#3523) opens one, so a new credential is tried
			// within seconds and the chip clears on that check-in
			// (ut-docs#3533). A kick outside a window is consumed and the
			// wait goes on; the check-in the wait ends in satisfies it.
			timer := time.NewTimer(sched.next(err))
		wait:
			for {
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
					break wait
				case <-hooks.Kick:
					if err != nil && !operatorWindowOpen(operatorNow()) {
						continue
					}
					timer.Stop()
					break wait
				}
			}
		}
	}()
}

// snapshotItemType reports a row's item type, "standard" when the column is
// empty (ut-docs#4214).
func snapshotItemType(t string) string {
	if t == "" {
		return catalogtypes.ItemTypeStandard
	}
	return t
}

// logPushError logs a failed snapshot / order-tracking push. A cloud 402
// plan_required (the store lapsed between this tick's 200 sync and the
// push) is quiet — Debug, so nothing reaches the problems ring (ADR-0148
// §5, ut-docs#4313); tick has cached its block (pushRefused), so the
// ADR-0148 gate keeps the next ticks quiet (ut-docs#4385). Anything else
// warns as before. Neither push stores its hash on error, so both retry
// once the store is paid.
func logPushError(what string, err error) {
	if _, ok := planRequired(err); ok {
		logging.L().Debugf("cloudsync: %s refused: store has no paid plan (402)", what)
		return
	}
	logging.L().Warnf("cloudsync: %s failed (will retry): %v", what, err)
}

// ackShopDetailsWithdrawal clears shopdetails.KeyWithdrawPending once the
// cloud answered (2xx or 402) a POST that carried the withdrawal (ADR-0238
// d2), unless the shop re-ticked sharing meanwhile. Best-effort: a failed
// write sends the withdrawal again next time, which the cloud treats as a
// no-op.
func ackShopDetailsWithdrawal(ctx context.Context, settings *data.SettingsRepo, req syncRequest) {
	if len(req.devices) == 0 || !shopdetails.IsWithdrawal(req.devices[0][shopDetailsField]) {
		return
	}
	if v, _, err := settings.Get(ctx, shopdetails.KeySharing); err != nil || strings.TrimSpace(v) != shopdetails.SharingOff {
		return
	}
	if err := settings.Set(ctx, shopdetails.KeyWithdrawPending, ""); err != nil {
		logging.L().Debugf("cloudsync: shop details withdrawal ack not recorded: %v", err)
	}
}

// reportAfterDirectives says whether tick posts the device report again after
// the directives: a directive changed it, or the main till's catalogue has
// just stopped being the one the cloud accepted (ut-docs#8365). Never after
// a refusal in this tick.
func reportAfterDirectives(directiveChanged, isMainTill, wasInSync, inSyncNow, refusedMidTick bool) bool {
	return (directiveChanged || (isMainTill && wasInSync && !inSyncNow)) && !refusedMidTick
}

// pushMainSnapshot is the main till's snapshot push in tick. It returns
// whether the catalogue was in sync before the push, which tick hands to
// reportAfterDirectives (ut-docs#8365).
func pushMainSnapshot(ctx context.Context, cfg *config.Config, db *sql.DB, tilePositions func(context.Context) (map[string]int, error)) (wasInSync bool, err error) {
	wasInSync = catalogInSync()
	return wasInSync, pushSnapshotIfChanged(ctx, cfg, db, tilePositions)
}
