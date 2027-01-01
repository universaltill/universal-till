package data

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// SyncAdminRepo serves LAN sync increment D2b (ADR-0011): the primary dumps
// its admin-managed state (catalog, users, settings, translations) as one
// bundle; a replica applies it wholesale — primary wins. A whole-bundle
// fingerprint replaces per-table cursors so deletes propagate too.
type SyncAdminRepo struct {
	db *sql.DB

	// ut-docs#1368: DumpAdmin's last result, keyed on the
	// sync_admin_version.generation it was scanned under (migration 022's
	// triggers bump that counter on every write to any adminTables entry).
	// An unchanged-poll from a replica then costs one single-row SELECT
	// instead of the full 34-table scan + marshal + hash. Per process and
	// per repo instance; the counter itself lives in the DB, so a second
	// instance (or a restart) just starts cold and converges.
	mu         sync.Mutex
	cacheGen   int64
	cache      AdminBundle
	cacheFP    string
	cacheValid bool
}

func NewSyncAdminRepo(db *sql.DB) *SyncAdminRepo { return &SyncAdminRepo{db: db} }

// adminTable describes one synced table. Order is FK-safe for inserts;
// deletes run in reverse. All synced PKs are TEXT.
type adminTable struct {
	name        string
	pk          []string
	hasIsActive bool   // fallback when a hard delete is FK-blocked (sales history)
	activeCol   string // overrides the retire-in-place column name when the
	// table's own soft-delete flag isn't literally named "is_active" (e.g.
	// tables.enabled). Only meaningful together with hasIsActive.
	unique []string // non-PK UNIQUE columns, mangled on that fallback: a
	// kept-but-retired row must release values like sku/username, or the
	// primary's row upserts into a UNIQUE violation and the whole apply
	// rolls back — on every pull, forever.
	skipCols []string // till-LOCAL columns that must never travel: excluded
	// from the dump and ignored on apply even if an older primary sends them
	// — an existing local value (e.g. payment_methods.plugin_id) is left
	// exactly as-is, never overwritten either way.
	redactCols []string // SECRET columns that must never travel, stronger
	// than skipCols: excluded from the dump like skipCols, but also forced
	// to NULL on every apply, on every row, even one that already existed
	// locally. Required for anything a replica could otherwise end up
	// holding through a path OTHER than this table's own incremental sync
	// (ut-docs#405: a replica enrolled via a full-DB-snapshot join already
	// has the primary's real tills rows, bearer_hash included, baked in
	// from day one — skipCols's "leave it alone" would let that real
	// secret sit there forever; redactCols actively scrubs it every pull).
	stickyNonBlankCols []string // columns where a blank (NULL/'') incoming
	// value never overwrites an existing non-blank local value, even though
	// the column otherwise travels normally (unlike skipCols, a real
	// incoming value still wins and does write through — this only refuses
	// a blank one). Mirrors CatalogRepo.UpdateVariant's own long-standing
	// SET sku = COALESCE(NULLIF(?, ''), sku): blank has never meant "clear
	// it" anywhere else in this codebase, and the generic upsert below is
	// the one path that didn't follow that rule (ut-docs#2246) — a still-
	// behind primary's blank sku kept invalidating item_variants.sku
	// backfillCodelessSyncedVariants had already fixed, on every poll.
	scrubOnRetire []scrubCol // PERSONAL-DATA columns blanked on the FK-
	// blocked retire-in-place (ut-docs#3253): the primary dropped the row
	// (a GDPR erasure is the only way a customer leaves it), so a replica
	// that must keep the row for its own sales' FK keeps an empty shell,
	// never the person. A column listed here is not also mangled by
	// `unique` — NULL already releases a UNIQUE value.
	onPrune func(ctx context.Context, tx *sql.Tx, id any) error // runs in
	// the apply tx after deleteMissing hard-deletes or retires a row of
	// this table, with the row's (single-column) PK.
}

// scrubCol is one scrubOnRetire column and the SQL literal it is set to.
type scrubCol struct{ col, val string }

// adminTables is the shop-wide state a replica mirrors. Deliberately NOT
// here: inventory/stock (additive movements, D3), sales, sessions,
// item_images (files don't travel — D2 limit).
//
// registers and stock_locations were excluded here from ut-docs#1584 until
// ut-docs#1590: both `name` fields read as shop-wide, but until #1590 the
// admin pages that create them (`/registers`, `/locations`) had no
// primary-only check, so a manager could create either directly on a
// satellite — and a freshly-created row has no shift/sale/inventory
// history yet to FK-block ApplyAdmin's deleteMissing from erasing it
// outright on the very next admin pull. #1590 closed that gap
// (POSRepo.CreateRegister/CreateStockLocation and their rename/activate
// siblings now refuse on a replica via requirePrimary in
// registers_page.go/locations_page.go, same pattern as
// plugins_store_page.go's replica_use_primary gate), so both are now safe
// to sync — see TestAdminApplyLeavesRegistersAndStockLocationsUntouched's
// replacement, TestAdminDumpApplyRoundTrip_RegistersAndStockLocations, for
// the regression guard covering the new behaviour. Registers' shop-wide
// need was already met at enrollment time regardless:
// CreateRegisterForEnrolment runs on the PRIMARY (POST /api/sync/enroll),
// so a joining till's own register already exists shop-wide before the
// till's first sale, via the initial full-DB-snapshot join rather than
// ongoing sync.
//
// plugin install tables — rows without the Ed25519-verified plugin FILES
// would leave a replica with phantom plugins, so the installed set travels
// as its own registry bundle instead (GET /api/sync/plugins, ut-docs#460 /
// ADR-0011 amendment 2026-08-08: SyncPluginsRepo) and each replica
// re-fetches + re-verifies every listing from the marketplace itself.
// plugin_settings IS here, but only its GLOBAL-scope rows travel (shop-wide
// config like a payment gateway's secret key); register/user-scoped rows
// stay per-till. See applyPluginSettings for its special apply semantics.
var adminTables = []adminTable{
	{name: "tax_codes", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}},
	// ut-docs#1610: brands gained is_active in migration 004 so an FK-blocked
	// prune retires the row (is_active = 0) like every other table here whose
	// UNIQUE column doubles as its display name, instead of only mangling
	// name and leaving nothing that marks the row as retired.
	{name: "brands", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}},
	// ut-docs#1898/#1610: categories gained is_active in migration 017 so an
	// FK-blocked prune retires the row (is_active = 0) instead of leaving it
	// permanently active with no signal it was ever pruned. No `unique` entry
	// here (unlike brands/tax_codes/users/stock_locations/registers): unlike
	// those five, categories.name carries no DB UNIQUE constraint, so the
	// mangle step deleteMissing runs for `unique` columns would have nothing
	// to free and nothing to protect — only the is_active flag applies.
	{name: "categories", pk: []string{"id"}, hasIsActive: true},
	// ut-docs#3253: a customer the primary erased but this replica's own
	// sales still reference retires as an anonymous shell (name '' — the
	// readers in pos_repo.go skip it — and no contact data), and their name
	// leaves this till's parked baskets too. notes and phone_e164
	// (ut-docs#3200) are personal data like the rest.
	{name: "customers", pk: []string{"id"}, unique: []string{"loyalty_no"},
		scrubOnRetire: []scrubCol{{"name", "''"}, {"phone", "NULL"}, {"email", "NULL"}, {"address", "NULL"}, {"loyalty_no", "NULL"},
			{"notes", "NULL"}, {"phone_e164", "NULL"}, {"postcode", "NULL"}, {"marketing_consent_at", "NULL"},
			{"company_name", "NULL"}, {"vat_number", "NULL"}, {"billing_address", "NULL"},
			{"delivery_address", "NULL"}, {"delivery_phone", "NULL"}, {"delivery_instructions", "NULL"},
			{"address_company", "NULL"},
			{"address_line1", "NULL"},
			{"address_line2", "NULL"},
			{"address_line3", "NULL"},
			{"address_line4", "NULL"},
			{"address_city", "NULL"},
			{"address_region", "NULL"},
			{"address_country", "NULL"},
			{"billing_company", "NULL"},
			{"billing_line1", "NULL"},
			{"billing_line2", "NULL"},
			{"billing_line3", "NULL"},
			{"billing_line4", "NULL"},
			{"billing_postcode", "NULL"},
			{"billing_city", "NULL"},
			{"billing_region", "NULL"},
			{"billing_country", "NULL"},
			{"delivery_company", "NULL"},
			{"delivery_line1", "NULL"},
			{"delivery_line2", "NULL"},
			{"delivery_line3", "NULL"},
			{"delivery_line4", "NULL"},
			{"delivery_postcode", "NULL"},
			{"delivery_city", "NULL"},
			{"delivery_region", "NULL"},
			{"delivery_country", "NULL"}},
		onPrune: func(ctx context.Context, tx *sql.Tx, id any) error {
			return stripCustomerFromHeldSales(ctx, tx, fmt.Sprint(id), false)
		}},
	// ut-docs#8120 slice 3: a note per visit follows its customer to every
	// till (read-only there). After customers (FK); a customer's erasure
	// deletes its notes on the main till and the next pull prunes the copies.
	{name: "customer_visit_notes", pk: []string{"id"}},
	// Owner 2026-12-12: a customer's Address and Billing address with history
	// (valid_from/valid_to). Same FK order and erase rule as the notes.
	{name: "customer_address", pk: []string{"id"}},
	// plugin_id is till-local derived state (which plugin installed on THIS
	// till owns the method) — importing it re-hijacks a repaired built-in
	// from a not-yet-upgraded primary (ADR-0031).
	{name: "payment_methods", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}, skipCols: []string{"plugin_id"}},
	{name: "users", pk: []string{"id"}, hasIsActive: true, unique: []string{"username"}},
	// ut-docs#3149: per-OPERATOR display preferences (theme, browsing mode)
	// follow the person to every till in the shop — unlike the till-wide
	// theme key, which is per-station (#2783). FKs onto users(id), so it
	// sits after users (upserts forward, deletes in reverse). Pure PK-only
	// rows, no is_active: nothing FKs onto them, so a prune never blocks.
	// The main till's bundle is authoritative, so the write path must land
	// on (or write through to) the main till. Its three sync_admin_version
	// triggers ship in migration 061.
	{name: "user_display_settings", pk: []string{"user_id", "key"}},
	// ut-docs#1590: registers and stock_locations became safe to sync once
	// /registers and /locations gated create/rename/activate to
	// primary-only (see this var's own top comment for the full trace).
	// stock_locations MUST precede registers here: registers.location_id
	// FKs onto stock_locations(id), upserts run forward through this list
	// (ApplyAdmin phase 2), and deletes run in reverse (phase 1) — so this
	// order is also what lets a retired/deleted register clear before its
	// stock location does.
	{name: "stock_locations", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}},
	{name: "registers", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}},
	// ut-docs#1554: role_permissions is runtime-mutable (AuthRepo.
	// SetRolePermission, from the permission matrix editor) and was missing
	// from this list entirely — a manager revoking e.g. `refund` from
	// cashiers on the primary left every satellite still granting it, with
	// nothing to catch the drift. This is the security-relevant half of
	// #1554; roles and permission_actions are included alongside it even
	// though today they're migration-seeded only (no runtime INSERT
	// anywhere) and so happen to already match across tills — but that
	// match holds only "because every till seeds them identically," the
	// exact fragility #1554 calls out (a future custom-roles feature, or
	// two tills mid-rollout on different migration versions, would break
	// it silently). That custom-roles feature now exists (ADR-0128,
	// ut-docs#3165): roles created by a save_role directive on the main till
	// travel here with label/origin, and ApplyAdmin prunes a local
	// origin='cloud' role the bundle no longer carries (built-in rows are
	// still never pruned). roles/permission_actions have no FK dependencies
	// of their own; role_permissions FKs onto both, so it must apply after —
	// ordered accordingly here.
	{name: "roles", pk: []string{"role"}},
	{name: "permission_actions", pk: []string{"action"}},
	{name: "role_permissions", pk: []string{"role", "action"}},
	{name: "items", pk: []string{"id"}, hasIsActive: true, unique: []string{"sku"}},
	{name: "item_barcodes", pk: []string{"barcode"}},
	// Owner 2026-12-13: a photo added on the main till must show on every
	// till. Thumbnail rows only (scanAdmin filters; applyAdmin's prune skips
	// every other role). After items (FK). Migration 158 adds the
	// sync_admin_version triggers; 042's sell-screen triggers fire on apply.
	{name: "item_images", pk: []string{"id"}},
	// stickyNonBlankCols: []string{"sku"} — ut-docs#2246: without this, a
	// primary still behind on ut-docs#1900 (or its own #2230 fix) that keeps
	// sending a blank sku for a variant this replica already backfilled
	// (see backfillCodelessSyncedVariants below) would have that backfill
	// undone on every single poll, changing the scannable code a shelf
	// label was just printed with. A real, non-blank incoming sku still
	// overwrites normally — this only refuses a blank one.
	{name: "item_variants", pk: []string{"id"}, hasIsActive: true, unique: []string{"sku"}, stickyNonBlankCols: []string{"sku"}},
	{name: "variant_barcodes", pk: []string{"barcode"}},
	// ut-docs#1900: reusable option sets (migration 017) are catalog
	// structure of exactly the same shop-wide kind as item_modifier_groups
	// below — the generated variants themselves already travel as
	// item_variants rows above, and a satellite that had the rows but not
	// the sets/links they came from would show the item's range with no
	// record of what it was generated from. Mutation is primary-only
	// (catalog/handlers.go's requirePrimary on every option-set route),
	// which is what makes syncing safe, same as #1667's reasoning for the
	// modifier tables. Ordered for their FKs: option_set_values ->
	// option_sets; item_option_sets -> items + option_sets;
	// item_variant_options -> item_variants + option_set_values (all
	// applied after items/item_variants above). option_sets has a real
	// is_active plus UNIQUE(name), so it retires like items on an FK-blocked
	// prune; option_set_values' UNIQUE is (option_set_id, value), and
	// mangling `value` alone keeps that pair unique too.
	{name: "option_sets", pk: []string{"id"}, hasIsActive: true, unique: []string{"name"}},
	{name: "option_set_values", pk: []string{"id"}, unique: []string{"value"}},
	{name: "item_option_sets", pk: []string{"item_id", "option_set_id"}},
	{name: "item_variant_options", pk: []string{"variant_id", "option_set_value_id"}},
	{name: "related_items", pk: []string{"item_id", "related_item_id"}},
	// ut-docs#1667: same shape as #1546 (tables/kitchen_stations) — catalog
	// structure that reads shop-wide but was missing from this list
	// entirely, found while classifying every table for #1586's schema-drift
	// guard. item_modifier_groups is shop-wide and, since ADR-0101
	// (ut-docs#2399, migration 034), no longer FKs onto items at all — it
	// sits after items only because every link table below it does, and
	// keeping the block together reads better; item_modifier_options FKs
	// onto item_modifier_groups(id), so it must apply after that. Both
	// have a real is_active column (the app's
	// own CreateGroup/UpdateGroup and CreateOption/UpdateOption never hard-
	// delete), so hasIsActive mirrors items/item_variants above. Mutation is
	// now gated primary-only in catalog/handlers.go's requirePrimary (same
	// #1590 pattern as registers/locations), which is what makes this safe
	// to sync: without that gate, a satellite-created modifier would just
	// vanish on the next admin pull instead of failing loudly up front.
	// ModifierRepo.DeleteGroup DOES hard-delete and IS wired, to POST
	// /api/catalog/modifier-group/delete (ADR-0101 Decision 2), behind the
	// same requirePrimary gate; DeleteOption is still unwired — whoever
	// wires it up must gate it the same way.
	{name: "item_modifier_groups", pk: []string{"id"}, hasIsActive: true},
	// ADR-0090 / ut-docs#2013: which items use which modifier group, now
	// that a group is shareable — catalog structure of exactly the same
	// shop-wide kind as item_option_sets above, and a satellite that had
	// the groups but not the links would show every item with no
	// customization step at all. FKs onto items(id) and
	// item_modifier_groups(id), both applied above, so it sits here; a pure
	// link row with a composite PK and no is_active, same as
	// item_option_sets (an FK-blocked prune can't happen — nothing FKs onto
	// a link row). Mutation is primary-only via the same requirePrimary
	// gate already covering item_modifier_groups/options. Its three
	// sync_admin_version triggers ship in migration 025.
	{name: "item_modifier_group_links", pk: []string{"item_id", "group_id"}},
	// ut-docs#7870 (ADR-0246): the shop's tag vocabulary and which item
	// carries which tag — catalogue structure of the same shop-wide kind as
	// the link tables around it; a replica without them would show every
	// item untagged and its tag filter empty. tags sits before item_tags
	// (item_tags FKs onto tags(id) and items(id), items is applied above).
	// tags.id is derived from tag_key (tagID), so a tag removed as unused
	// and written again arrives under the id the replica already knows and
	// the upsert never meets the UNIQUE tag_key under another id; tag_key
	// is still listed as unique for the FK-blocked-prune mangle, though
	// nothing but item_tags (ON DELETE CASCADE) references a tag. Mutation
	// is primary-only through the catalogue's requirePrimary gate. Their
	// sync_admin_version triggers ship in migration 143.
	{name: "tags", pk: []string{"id"}, unique: []string{"tag_key"}},
	{name: "item_tags", pk: []string{"item_id", "tag_id"}},
	// ADR-0094 / ut-docs#1915: which CATEGORIES offer which modifier group,
	// so every item in the category inherits it at sale time — catalog
	// structure of exactly the same shop-wide kind as
	// item_modifier_group_links above, and a satellite that had the groups
	// but not the category links would offer every item in a category none
	// of its inherited groups. Pure link rows, no is_active, no UNIQUE
	// beyond the PK, same as item_modifier_group_links. FKs onto
	// categories(id) and item_modifier_groups(id), both already applied
	// above, so it must sit after them. Mutation is primary-only via the
	// same requirePrimary gate covering item_modifier_groups/options (the
	// editor surface itself is ut-docs#2284's card, not built by #1915).
	// Its three sync_admin_version triggers ship in migration 031.
	{name: "category_modifier_group_links", pk: []string{"category_id", "group_id"}},
	// ADR-0094 / ut-docs#1915: which items have DECLINED a category-inherited
	// modifier group (presence-only — opting back in is deleting the row).
	// Same shop-wide catalog structure as the two link tables above: a
	// satellite missing an opt-out would offer a group the primary's admin
	// deliberately removed from that item. FKs onto items(id) and
	// item_modifier_groups(id), both applied above. Its three
	// sync_admin_version triggers ship in migration 031.
	{name: "item_modifier_group_opt_outs", pk: []string{"item_id", "group_id"}},
	{name: "item_modifier_options", pk: []string{"id"}, hasIsActive: true},
	{name: "promotions", pk: []string{"code"}, hasIsActive: true},
	{name: "shortcut_buttons", pk: []string{"barcode"}},
	// ut-docs#1546: the floor plan and kitchen routing are shop-wide setup,
	// not per-till state, and were missing from this list entirely. Reported
	// from the pilot pair on 2026-09-04 — "I added a table in the main till
	// but it didn't sync with the secondary" — and it is worse than one
	// table: a satellite could not see the floor plan at all, so it could
	// neither take nor settle a table order, and kitchen tickets routed on
	// the primary went nowhere from the satellite. Ordered after items and
	// categories because the two route tables carry FKs onto both.
	// A hard delete is FK-blocked once a table has ever been referenced by a
	// sale/held-sale — the app itself never hard-deletes a table (it always
	// soft-disables via SetTableEnabled, tables.enabled), but the sync
	// fallback needs to mirror that convention too, or a hard-deleted-but-
	// used row would silently stay a permanent ghost on the satellite (found
	// in review, ut-docs#1546): retire in place via the table's own
	// `enabled` column, same shape as the is_active fallback above.
	{name: "tables", pk: []string{"id"}, hasIsActive: true, activeCol: "enabled"},
	// printer_address is till-LOCAL and must not travel (ut-docs#1546 review,
	// caught independently by a second concurrent cycle sweeping this same
	// PR). The field accepts a network address OR a device path (see
	// help/*/kitchen-stations.md), and a device path is local by
	// construction: a satellite inheriting the primary's "/dev/usb/lp0" would
	// print the primary's kitchen tickets to whatever happens to be plugged
	// into its own first USB port, or nowhere. With the column skipped, a
	// routed line falls back to the satellite's own default kitchen printer
	// (kitchen_print.go). Same shape as payment_methods' skipCols above.
	{name: "kitchen_stations", pk: []string{"id"}, skipCols: []string{"printer_address"}},
	{name: "item_station_routes", pk: []string{"item_id", "station_id"}},
	{name: "category_station_routes", pk: []string{"category_id", "station_id"}},
	{name: "translation_overrides", pk: []string{"locale", "key"}},
	{name: "settings", pk: []string{"key"}},
	// ut-docs#1669: admin-manageable per-jurisdiction defaults, plain PK-only
	// like settings above — no is_active/soft-delete column, and none is
	// needed: CountrySettingsRepo.Delete() already restores a BUILTIN
	// country to its shipped defaults instead of removing the row (so a
	// builtin row is never actually absent from a primary's dump — except
	// across versions: a primary that predates a builtin-adding migration
	// such as 051 (PT, ut-docs#2963) prunes that row on a newer satellite
	// until the primary upgrades too), and a
	// genuinely operator-created country being hard-deleted shop-wide on
	// prune is the correct behavior, not a gap to guard against. The
	// ADR-0040 archive_min_days floor is re-enforced separately in
	// ApplyAdmin below, since this generic upsert path bypasses
	// CountrySettingsRepo.Upsert()'s own validation.
	{name: "country_settings", pk: []string{"code"}},
	// pk is the surrogate uuid, not (plugin_id,key,scope,scope_id): that
	// table-level UNIQUE constraint includes scope_id, which is NULL on
	// global rows, and SQLite treats NULLs as distinct -- ON CONFLICT on
	// it would never fire. ux_plugin_settings_global (migration 053,
	// ut-docs#787) IS a real, targetable unique constraint for global
	// rows ((plugin_id, key) WHERE scope='global') -- applyPluginSettings
	// still doesn't upsert against it: its per-plugin diff first deletes
	// any local global row whose (id, key) the bundle doesn't carry, so the
	// id upsert can't collide (see applyPluginSettings' own comment).
	{name: "plugin_settings", pk: []string{"id"}},
	// ut-docs#1670: plugin_storage is generic plugin-private KV storage in
	// general (per-plugin local state), but FiscalRegisterDEPluginID's
	// fiscal_register:-prefixed rows back the shop-wide German TSE
	// till-register (ADR-0072/ut-docs#1106, FiscalRegisterDEStore) -- the
	// exact #1546 shape (shop-wide state missing from sync). Only that
	// plugin's fiscal_register:-prefixed rows travel: the dump filter below
	// (DumpAdmin) scopes on BOTH plugin_id and key prefix, and
	// applyFiscalRegisterStorage's scoped diff (mirroring
	// applyPluginSettings just above) never touches any other row --
	// scoping by plugin_id too (not prefix alone) matches every other
	// plugin_storage accessor in this codebase, all of which key on
	// plugin_id (see FiscalRegisterDEPluginID's own doc comment in
	// fiscal_repo.go) -- without it, an unrelated plugin choosing a key
	// that happens to start with the same literal prefix would have its
	// own private state deleted and broadcast by this entry (found in
	// review, empirically confirmed with a throwaway third-party-plugin
	// row: it was pruned on apply and appeared in the primary's dump).
	{name: "plugin_storage", pk: []string{"plugin_id", "key"}},
	// The shop's till roster (ut-docs#405) — so a replica's sync chip / the
	// /tills page has something real to show instead of an always-empty
	// local table (this table used to be primary-only: only InsertTill,
	// called from the enrolment handler on the primary, ever wrote to it).
	// Both redacted columns share the same reason redactCols exists at all
	// (see that field's comment): a replica can already hold a REAL value
	// for either one through a path other than this table's own sync (the
	// enrolment snapshot is a full-DB copy, ut-docs#368) — skipCols's
	// "leave whatever's there alone" would let a stale-or-secret value sit
	// forever; redactCols actively clears it on every single apply.
	//   - bearer_hash: EVERY till's sync-auth secret, must never leave the
	//     primary at all. See migration 030 for why the column had to
	//     become nullable to support force-NULLing it.
	//   - last_seen_at: not secret, just would-be-stale — a snapshot-joined
	//     replica starts with the primary's real timestamps baked in, and
	//     they'd never update again (nothing but the primary ever writes
	//     this column). Redacting it means a replica honestly shows "—"
	//     for a sibling's last-seen time instead of a timestamp that can
	//     be arbitrarily old. It's also NEVER put in skipCols instead:
	//     TillByBearerHash touches it on every single authenticated sync
	//     call, so including it in the dump at all would move the whole
	//     bundle's fingerprint on every pull, permanently defeating the
	//     ?have= unchanged-poll check for the ENTIRE bundle, not just this
	//     table — pinned by TestAdminDumpFingerprint_StableAcrossTillAuthTouch.
	//   - bearer_issued_at, bearer_prev_hash, bearer_prev_expires_at: the
	//     main till's bearer-rotation state (migration 093, ut-docs#5198).
	//     The previous hash is a sync-auth secret like bearer_hash; the two
	//     timestamps are the main till's alone and would only go stale here.
	//   - device_id: the device id the till joined with (migration 118,
	//     ut-docs#7097); the main till's own bookkeeping for rename-keeps-row,
	//     never needed (or wanted) on a replica.
	{name: "tills", pk: []string{"id"}, redactCols: []string{"bearer_hash", "last_seen_at", "bearer_issued_at", "bearer_prev_hash", "bearer_prev_expires_at", "device_id"}},
}

// nonAdminTables is every OTHER table in the schema, one reason each for why
// it deliberately does NOT travel in the admin bundle. TestSchemaTablesAreClassified
// (schema_drift_test.go) fails CI the moment a new migration adds a table
// that ends up in neither this map nor adminTables above — the guard
// ut-docs#1586 asked for after ut-docs#1546 showed a shop-wide table
// (tables/kitchen_stations) can sit unsynced for a long time with nothing to
// catch it.
//
// A wrong "safe to exclude" verdict here reproduces that exact bug, just
// laundered through a passing CI check — so a table whose classification is
// genuinely uncertain is flagged with an open question and its own follow-up
// card below, NOT guessed into either list. Deciding those is explicitly
// this card's non-goal (ut-docs#1586): a guard classifying "should probably
// sync but doesn't yet" as settled would be exactly the rushed re-scoping
// ut-docs#1554 split out to avoid.
//
// Grouped by why, not alphabetically — the reason is what matters to a
// reviewer of a future migration, and several tables share one.
var nonAdminTables = map[string]string{
	"sale_customer_address": "which address rows of the customer a sale used (migration 155): a till-local link written with the sale, like the sales it belongs to; wiped with the customer",
	// ut-docs#7941: the staff roster (names only, "who did it?"). OPEN: it
	// should reach every till of the shop (a roster slice with its own bundle
	// section and ADR-0155 §3 decision for the cloud); until then each till
	// keeps its own list, so it is classified here, not guessed as synced.
	"staff": "the staff roster (names only) for the sale screen's who-did-it picker (ut-docs#7941) — per-till for now, NOT yet synced to other tills; the roster-sync slice moves it to adminTables",
	// ut-docs#7306 (ADR-0063 Amendment 1): which payee rows this till kept because the main till's bundle lacks them.
	"payee_kept_local": "ids of payout-only worker rows this till kept locally because the main till's bundle does not carry them (ut-docs#7306) — per-till marker, never synced",
	// ut-docs#8637 (ADR-0270): the main till's snapshot upload queue.
	"plugin_cloud_snapshot":        "plugin snapshots awaiting upload to the cloud — till-local, written only on the main till, never synced",
	"plugin_cloud_snapshot_switch": "per-snapshot switch state and cloud deletes owed (ut-docs#8637) — till-local, written only on the main till, never synced",
	// ut-docs#3697 (ADR-0149 §3): the plugin-records channel.
	"plugin_record_outbox": "this replica's queued plugin records, sent to the main till by POST /api/sync/plugin-records — till-local operational bookkeeping, never synced (ut-docs#3697)",
	"plugin_record_inbox":  "the main till's ledger of plugin records it already applied (dedupe) — till-local, never synced (ut-docs#3697)",
	"plugin_snapshot":      "a plugin's main-owned snapshot values — NOT a generic admin table: they travel as the bundle's additive plugin_snapshots section (AdminBundle.PluginSnapshots), replaced wholesale on a replica, with their own generation triggers (migration 120, ut-docs#3697)",
	// Already named in this var's own top comment above.
	"sales_pushed":            "which of this till's own sales the main till has accepted (ut-docs#7596): replica-local push bookkeeping, never synced",
	"register_devices":        "which device each register belongs to (ut-docs#7098): this till's own link table, rebuilt by enrolment on each till, never synced",
	"notifications":           "this till's own notification centre rows (ADR-0193): local producers and the cloud notices this device pulled (ADR-0176); per-till read state, never synced; a satellite gets the main till's cloud rows over /api/sync/notices (ut-docs#7579), never through the admin bundle",
	"sessions":                "till-local login sessions — meaningless off the issuing till",
	"gallery_file_state":      "which gallery picture files are on THIS till's disk (migration 141, ut-docs#7101): download and cache bookkeeping, per-till, never synced; a replica gets the files over /api/sync/assets and checks the disk",
	"till_capabilities":       "what each enrolled till reported it can do (ADR-0259): the main till's own bookkeeping, never synced",
	"order_no_issued":         "which order number the main till gave to which sale id (ADR-0259 idempotency token): till-local, never synced",
	"item_photo_outbox":       "item photos this till took and has not yet handed to the main till (owner 2026-12-13): till-local send queue, deleted once the main has the photo; travels in a full backup only",
	"payment_attempts":        "this till's own record of one card-present payment attempt (ut-docs#6455, ADR-0198 §2.3): written before the tap, settled against the provider; till-local, so no journal, snapshot, bundle or roster — it travels in a full backup only",
	"payment_leg_journal":     "this till's own append-only journal of every electronic payment leg (ut-docs#6653, ADR-0136 Decision 9): written before the provider is asked, closed in the sale's own transaction, read at boot to return a capture that never became a sale; till-local, so no journal, snapshot, bundle or roster — it travels in a full backup only",
	"fiscal_sign_journal":     "this till's own journal of every fiscal.sign.ask it sent (ut-docs#7021, ADR-0044 D1): written before the ask, deleted when the sale commits, kept as signed-no-sale when the sale failed after signing; till-local, so no journal, snapshot, bundle or roster — it travels in a full backup only",
	"card_readers":            "this till's own card reader registry (ut-docs#6566): provider reader ids are device specific, so it never leaves the till — no journal, snapshot, bundle or roster; it travels in a full backup only",
	"card_reader_credentials": "the identity of a paired phone card reader (ut-docs#6538, ADR-0198 §6.3): the SHA-256 of its bearer and the TLS pin it was approved on; a credential of THIS till's own readers, so it never leaves the till — no journal, snapshot, bundle or roster; it travels in a full backup only",
	"setting_meta":            "the version (ver, origin, time) of each typed-registry core setting on THIS till, the base of the cloud's conditional remote edit (shop-config design, migration 118); only the main till reports it and a replica never originates a shop-wide value, so the value syncs in `settings` and its version stays till-local; it travels in a full backup only",
	"refund_attempts":         "which refund_attempt_id already became a recorded return (ut-docs#7846): till-local dedupe, written in the return's own transaction; never synced, travels in a full backup only",
	"refund_leg_refunds":      "what each refund sent back to each original payment leg (ut-docs#6649): till-local netting state, written after the provider approved; a sale without rows falls back to netting the method's earlier refunds, so nothing needs to leave the till",
	"refund_leg_choices":      "what the refund form asked for (sale line quantities, method, chosen payment) beside the journal leg it opened (ut-docs#7692): till-local, read only to refill the refund screen while that refund is unconfirmed; ids only, so nothing needs to leave the till",

	// Migration runner's own bookkeeping (created by internal/db's migrator,
	// not a numbered migration file itself) — which migrations have applied
	// to THIS till's database. Syncing it would be circular in the same way
	// as sync_journal_quarantine/schema_lineage below.
	"till_change_events": "this till's own outbox of change events to the cloud, never synced (ADR-0200)",
	"schema_migrations":  "this till's own applied-migrations record — migration-runner-internal, not app data",
	// ut-docs#1368: the one-row generation counter migration 022's triggers
	// bump on every write to an adminTables entry, read by DumpAdmin to
	// decide whether its cached bundle is still current. Sync-internal by
	// construction (it describes THIS database's admin state), and syncing
	// it would be circular: applying it on a replica would fire nothing
	// useful and its own value is meaningless off the till that counted it.
	"sync_admin_version": "DumpAdmin's cache-invalidation counter for this till's own admin tables — sync-internal, per-database",
	// ut-docs#2501: migration 042's one-row counter bumped by triggers on
	// price_history and item_images (the two sell-screen inputs
	// sync_admin_version does not cover), read with it by
	// SellScreenRepo.SellScreenVersion to invalidate internal/ui's
	// in-memory sell-screen tile cache. Same reasoning as
	// sync_admin_version above: it describes THIS database's own writes.
	"sell_screen_version": "sell-screen tile cache's invalidation counter for this till's own price_history/item_images writes — sync-internal, per-database",

	// Inventory/stock: D3's own additive-movement sync (ADR-0011), a
	// separate mechanism from this bundle — already named above.
	"inventory":               "current stock levels — D3's own additive-movement sync, not this bundle",
	"stock_movements":         "additive stock ledger — D3's own sync stream",
	"stock_movements_archive": "archived stock_movements rows — same D3 stream",

	// Sales and everything hung off a sale_id/receipt: already named above
	// ("sales"). A primary-wins bundle that prunes anything missing from the
	// sender's dump (deleteMissing) is the wrong shape for an append-only
	// ledger — a history row present locally but absent from the sender
	// would be pruned as if deleted, erasing real transaction history
	// instead of converging state. Each till keeps its own sales history;
	// cross-till reporting is export_repo.go's job, not LAN admin sync's.
	"sales":                                "per-till sale header — append-only ledger, wrong shape for this bundle",
	"sales_archive":                        "archived sales rows — same reasoning",
	"number_series":                        "this till's own stored receipt/invoice/order counters (ut-docs#6663) — per till, a synced copy would make two tills share a series",
	"held_sales":                           "a parked/suspended sale basket on this till — a primary-wins bundle with deleteMissing pruning would erase a satellite's own genuinely-parked orders on every pull, worse than not syncing (ut-docs#1672); since ADR-0093 (ut-docs#1920) it crosses tills by a live, idempotent write-through to the primary at park/resume time instead (internal/pages/held_sale_sync_proxy.go + sync_held_sales.go), which this exclusion is precisely what leaves room for",
	"held_sales_archive":                   "archived held_sales rows — same reasoning",
	"held_sales_tombstones":                "ADR-0093 Amendment B (ut-docs#2712): the primary's own 24h record of held sales it deleted, answering a replica's POST /api/sync/held-sales/claim — only meaningful on the primary that wrote it, per-database, never synced",
	"demo_instance":                        "ADR-0113 §1.2 (ut-docs#2687): the one-row public-demo template flag the start gate reads — per-database by definition, and syncing it would carry demo mode onto a real till (which then refuses to start), never synced",
	"sale_lines":                           "sale line items, child of sales — same reasoning",
	"sale_lines_archive":                   "archived sale_lines — same reasoning",
	"sale_line_modifiers":                  "modifier selections on a sold line, child of sale_lines — same reasoning",
	"sale_line_modifiers_archive":          "archived sale_line_modifiers — same reasoning",
	"sale_charges":                         "per-sale service charges, child of sales — same reasoning",
	"sale_charges_archive":                 "archived sale_charges — same reasoning",
	"sale_discounts":                       "per-sale/line discounts, child of sales — same reasoning",
	"sale_discounts_archive":               "archived sale_discounts — same reasoning",
	"sale_links":                           "sale-to-original-sale links (refunds/reprints), child of sales — same reasoning",
	"sale_links_archive":                   "archived sale_links — same reasoning",
	"payments":                             "tender records, FK'd to sales — same append-only-ledger reasoning",
	"payments_archive":                     "archived payments — same reasoning",
	"invoices":                             "fiscal invoices/credit notes, FK'd to sales — same reasoning",
	"invoices_archive":                     "archived invoices — same reasoning",
	"fiscal_sign_starts":                   "in-flight German TSE signing state, keyed 1:1 on sale_id — per-sale, per-till",
	"fiscal_order_starts":                  "in-flight German TSE order-capture (Bestellung-V1) state from fiscal.order.start (ADR-0138 D3), keyed 1:1 on the order's own id — per-order, per-till, same reasoning as fiscal_sign_starts above; an order captured on one till and tendered on another simply omits order_id (the honest degraded case)",
	"fiscal_tse_signatures":                "completed TSE signatures, keyed 1:1 on sale_id — per-sale, per-till",
	"fiscal_tse_reconciled_signatures":     "TSE signatures a fiscal.sign.reconcile.ask sweep confirmed after the fact for a sale that completed unsigned (ADR-0077 D3), keyed 1:1 on sale_id — per-sale, per-till, same reasoning as fiscal_tse_signatures above; kept as its own table so no receipt render path ever reads it (D4)",
	"fiscal_cashier_numbers":               "the number this till's signer knows each cashier by (ut-docs#8926), given at the first signed sale; it belongs to the till that signs, never synced",
	"fiscal_other_receipts":                "signatures of this till's signed receipts that are not a sale (ut-docs#8927) — it belongs to the till that signs, never synced",
	"fiscal_signing_outages":               "when this till's signing was skipped (breaker open or owner switch off) and how many sales were unsigned in it (owner decision 2026-12-11, migration 148) — per-till bookkeeping, never synced",
	"unsigned_sales_dispatch":              "which unsigned sales this till exported or sent, and the send retry state (owner decision 2026-12-11, migration 148) — per-sale, per-till, never synced",
	"shop_type_default":                    "this till's cache of the shop-type defaults (ADR-0254): seeded from the code templates, refreshed from the cloud by each till itself — never part of the LAN admin bundle",
	"setting_change_log":                   "the shop's setting history (ADR-0254, ut-docs#8123): written on the till that made the change, never part of the LAN admin bundle; for a paid shop the main till uploads it to the cloud later (ADR-0255, entry_id is the idempotency key)",
	"fiscal_device_receipts":               "what Turkey's ÖKC device printed for a sale, keyed 1:1 on sale_id — per-sale, per-till, same shape as fiscal_tse_signatures above",
	"fiscal_receipt_evidence":              "the QR payload + lines a fiscal.sign.ask signer returned for a sale (ut-docs#2880), keyed 1:1 on sale_id — per-sale, per-till, same reasoning as fiscal_tse_signatures above",
	"shifts":                               "cashier shift open/close, register-scoped — per-till operational history, same reasoning as sales",
	"shifts_archive":                       "archived shifts — same reasoning",
	"worker_allocations":                   "tip/service-charge pool allocations tied to a cashier + reset_batches — per-till operational history, same family as shifts/payments",
	"worker_allocations_archive":           "archived worker_allocations — same reasoning",
	"yuzde_usulu_pool_collections":         "Türkiye yüzde usulü pool collections a manager recorded on this till (ut-docs#988) — per-till operational history, exactly the same family as worker_allocations above (it is that ledger's collection-side twin)",
	"yuzde_usulu_pool_collections_archive": "archived yuzde_usulu_pool_collections — same reasoning",
	"report_archive":                       "this till's own X/Z report archive — per-till operational history, same reasoning as sales_archive",
	"report_definitions":                   "report definitions (ut-docs#7947): a cache, built-ins seeded from this till's own release and the shop's own reports fetched by each till from the cloud feed; never in the admin bundle",
	"sales_journal_uploads":                "which sales THIS till (the main till) has delivered to the cloud sales journal, and at which revision (ADR-0276, migration 165) — upload bookkeeping, never synced; a replica would believe it had sent sales it never did",
	"promotions_cloud_uploads":             "which promotions THIS (main) till has delivered to the cloud, and at which revision (ADR-0276, migration 167) — upload bookkeeping, never synced",
	"sales_aggregate_uploads":              "which daily sales rollups THIS till has already delivered to the cloud (ut-docs#2535, content-hash ledger) — only the primary uploads, and syncing it would make a replica believe it had sent days it never did",
	"day_record_uploads":                   "which daily packages of till and TSE records THIS till has already delivered to the cloud archive (ut-docs#8977): only the main till uploads, and syncing it would make a replica believe it had sent days it never did",
	"fiscal_export_uploads":                "which export files of the signing service THIS (main) till has delivered to the cloud archive (ut-docs#8977) — upload bookkeeping like day_record_uploads, never synced",
	"voucher_transactions":                 "per-sale voucher issue/redemption/top-up ledger (top-ups: ut-docs#4252) plus manager balance adjustments (ut-docs#4253) — same append-only reasoning as payments; stays per-till exactly like vouchers below (ut-docs#1668) — this till's own local ledger row, never dumped/applied. Its 'redemption' rows double as the cross-till idempotency key, (voucher_id, sale_id), ADR-0084 — see the vouchers entry below",

	// Plugin install machinery — already named above. The installed SET
	// travels as its own separately-fingerprinted bundle (SyncPluginsRepo,
	// GET /api/sync/plugins) and each replica re-verifies every listing
	// itself; these underlying rows never travel because a row without the
	// Ed25519-verified plugin FILES would leave a replica with a phantom
	// plugin.
	"plugins":                 "installed-plugin rows — travel via SyncPluginsRepo's own bundle, not this one",
	"plugin_catalog":          "cached marketplace listing metadata — re-fetched from the marketplace, never synced till-to-till",
	"plugin_entries":          "plugin-contributed menu/hook entries — recreated on re-install, not synced",
	"plugin_hooks":            "plugin-contributed hooks — recreated on re-install, not synced",
	"plugin_handover":         "this till's own core->plugin data handover flag (ut-docs#3157): each till migrates its own local data, so the flag is per-till and never synced",
	"plugin_provides":         "one installed plugin's declared capabilities (ADR-0129) — recreated on re-install, not synced",
	"plugin_markets":          "one installed plugin's declared markets (ADR-0129) — recreated on re-install, not synced",
	"plugin_schedules":        "one installed plugin's declared schedule ticks (ADR-0121 §8) — recreated on re-install, not synced",
	"plugin_revoked_releases": "mirror of the marketplace revocation feed (ut-docs#5658): every till polls and records it for itself; rewritten wholesale on each poll, so syncing it till-to-till would only race the feed",
	"plugin_install_status":   "install-progress bookkeeping — SyncPluginsRepo's own source table",
	"plugin_permissions":      "granted permissions for one installed plugin instance — recreated on re-install",

	// Sync's own internal bookkeeping — syncing the sync mechanism's state
	// to itself would be circular.
	"sync_journal_quarantine": "this till's own quarantined-sale bookkeeping — sync-internal",
	"sync_journal_failures":   "this main till's own count of journaled sales that keep failing to apply (ut-docs#7597) — sync-internal, never synced",
	"schema_lineage":          "this till's own migration/reset marker — sync-internal schema bookkeeping",
	"pending_pairings":        "in-flight LAN pairing requests — ephemeral, till-local",
	"sync_asset_ledger":       "which asset files this replica downloaded from the main (ut-docs#2785 prune bookkeeping) — sync-internal",

	// Live/ephemeral operational state: a periodic, primary-wins bundle is
	// the wrong mechanism for a lock or an event stream — applying a stale
	// snapshot of either would actively misbehave (a claim from a till
	// that's since gone offline would look permanently locked; a replayed
	// status event would re-fire a KDS notification).
	"table_claims":        "live table-service lock — ephemeral, re-established on demand, never meant to survive a periodic snapshot",
	"order_status_events": "live KDS status-change event stream — operational, not admin config",
	"reset_batches":       "this till's own EOD/Z-report reset marker — sync-adjacent bookkeeping, same family as report_archive",
	// ut-docs#582: self-order kiosk "pay at counter" orders — per-till
	// operational state (what THIS till's kiosk is waiting to hand over),
	// never a sale (no FK to sales, no money columns). Cross-till sync is
	// an explicit non-goal for v1 (a staff board at each till, same as
	// order_status_events above), and a primary-wins deleteMissing bundle
	// would be the wrong shape for it anyway — same held_sales/table_claims
	// reasoning: a satellite's own in-flight counter order must not be
	// pruned just because a periodic snapshot from elsewhere didn't carry it.
	"kiosk_counter_orders": "self-order kiosk pay-at-counter orders — per-till operational state, never a sale, no cross-till sync (v1 non-goal)",
	// ut-docs#4337: the main till's own record of the guest_order directive
	// results it applied and still has to (or already did) report to the
	// cloud — per-till delivery bookkeeping, like issue_reports_sent below.
	"till_tls_pinned":     "main-till record of which enrolled tills have authenticated over pinned LAN TLS, so their bearer is refused on plain HTTP — main-till bookkeeping, never synced (ut-docs#2737)",
	"guest_order_results": "guest_order directive results awaiting (or past) cloud delivery — per-till bookkeeping, never synced (ut-docs#4337)",
	"online_orders":       "website orders for pickup waiting at, or accepted by, the main till — main-till record, never synced (ut-docs#1418)",
	// ut-docs#4797: the till's record of each generic directive it applied,
	// so a re-delivery re-posts the result instead of applying twice.
	// ADR-0169 §9 (ut-docs#4768): channel orders are recorded on the main
	// till only; they are not a till sale and no other till shows them.
	"channel_orders":        "orders taken at a sales channel, recorded by the main till from a channel_order directive — main-till record, never synced (ut-docs#4768)",
	"channel_order_actions": "the main till's queued staff actions on channel orders, uploaded to the cloud — main-till bookkeeping, never synced (ut-docs#4768)",
	"channel_order_lines":   "lines of a channel order — main-till record, never synced (ut-docs#4768)",
	"delivery_signals":      "the main till's outbox of neutral availability.set / service.set signals for delivery channels — main-till bookkeeping, never synced (ut-docs#6583)",
	"directive_results":     "generic directive results kept so a re-delivered directive is not applied twice — per-till bookkeeping, never synced (ut-docs#4797)",
	// ADR-0161 §5 (ut-docs#4429): imports are applied only on the main
	// till; additional tills get the resulting catalogue rows, never the
	// foreign-id bookkeeping behind them.
	"import_source_links": "which local record an API-source import's (source, entity, external_id) became — main-till import bookkeeping, never synced (ut-docs#4429)",
	// ADR-0162 §4 (ut-docs#4463): only the main till pulls the cloud
	// catalogue; additional tills get the resulting catalogue rows, never
	// its refusal log. The link map itself travels read-only as its own
	// bundle (ut-docs#7183, ADR-0162 §4 amendment 2026-12-10).
	// ADR-0168 §5 (ut-docs#4748): the sealed customer import is applied on
	// the main till only; its salt and the erased-customer suppression
	// hashes stay on that till (the salt never leaves it).
	"customer_import_salt":      "this till's random salt for customer-import baselines and erasure hashes — main-till only, never synced, never leaves the till (ut-docs#4748)",
	"customer_cloud_refusals":   "customer revisions the cloud refused, retried after a back-off (ADR-0276, migration 166) — id, rev and a time only, upload bookkeeping, never synced",
	"customer_cloud_requests":   "which customer a my. save_customer request created, so a re-delivered request never creates twice (ADR-0276, migration 166) — ids and a time only, never synced",
	"customer_cloud_tombstones": "ids of customers erased on this (main) till and whether the cloud was told (ADR-0276, migration 166) — id and times only, upload bookkeeping, never synced",
	"customer_erasure_hashes":   "salted email/phone hashes of customers erased on this till, so an import never recreates them — main-till bookkeeping, never synced (ut-docs#4748)",
	"cloud_links":               "which local record a cloud catalogue row (entity, cloud_id) became — NOT an admin table: the main till serves it read-only as its own bundle (GET /api/sync/cloud-links, SyncCloudLinksRepo; entity, cloud_id, local_id, version, base; gen/echo per till), ADR-0162 §4 amendment 2026-12-10 (ut-docs#7183)",
	"cloud_links_sync_version":  "the change counter of the cloud-links bundle (ut-docs#7183) — sync-internal, per-database, same reasoning as sync_admin_version",
	"cloud_apply_failures":      "the latest refusal per pulled cloud catalogue row — main-till pull bookkeeping, never synced (ut-docs#4463)",
	"cloud_retired":             "option sets the cloud pull could only retire, whose delete it retries — main-till pull bookkeeping, never synced (ut-docs#4522)",
	"cloud_outbox":              "the main till's catalogue edits not yet answered by the cloud — main-till upload bookkeeping, never synced (ut-docs#4464)",
	"cloud_outbox_suppress":     "a flag row that lives only inside the pull's own write transaction — never synced (ut-docs#4464)",
	"stock_upload_outbox":       "the main till's changed on-hand rows not yet answered by the cloud — main-till upload bookkeeping, never synced (ut-docs#4763)",
	"stock_upload_state":        "this till's stock-upload stream id (the identity of its movement sequence) — main-till upload bookkeeping, never synced (ut-docs#4763)",

	// Local bookkeeping with no shop-wide meaning.
	"issue_reports_sent": "dedup record of bug reports already sent FROM this till",
	"audit_log":          "this till's own local action log (including per-till-scoped settings changes — see PerTillSettingPrefixes); a shop-wide combined audit view is a separate concern, not LAN admin sync's job",
	// ut-docs#1465: pre-tender void/comp/waste event log — same reasoning
	// as audit_log immediately above (an append-only, per-till action
	// record, not shop-wide admin config), plus the sales-family reasoning
	// above it: a primary-wins bundle with deleteMissing pruning is the
	// wrong shape for an append-only ledger. Cross-till shrinkage reporting
	// (the "Shrinkage & Loss" reports tab) reads only this till's own rows,
	// same as every other per-till operational-history table in this list.
	"shrinkage_events":          "pre-tender void/comp/waste event log — append-only per-till history, same reasoning as audit_log/sales",
	"age_verifications":         "ID-check outcome log for age-restricted sales (ut-docs#3340) — append-only per-till history written with each sale, same reasoning as shrinkage_events/sales",
	"age_verifications_archive": "archived age_verifications (reset-transactions twin, migration 057) — same reasoning",
	"shrinkage_events_archive":  "archived shrinkage_events (reset-transactions twin, migration 063, ut-docs#3452) — same reasoning",
	"no_sale_events":            "no-sale cash-drawer open log (ut-docs#2558, migration 064) — append-only per-till history, same reasoning as shrinkage_events; a replica's own opens reach the main till via the D3 journal (POST /api/sync/no-sales, ut-docs#3562), not this bundle",
	"no_sale_events_archive":    "archived no_sale_events (reset-transactions twin, migration 064) — same reasoning",
	"cleared_baskets":           "baskets cleared with New sale before tender (ut-docs#1122, migration 086) — append-only per-till history, same reasoning as no_sale_events; a replica's clears reach the main till via the D3 journal (POST /api/sync/cleared-baskets, ut-docs#4711), not this bundle",
	"cleared_baskets_archive":   "archived cleared_baskets (reset-transactions twin, migration 086) — same reasoning",

	// Resolved classification (ADR-0099, ut-docs#2348, closing the question
	// ut-docs#1671 deferred): correctly excluded. NOT a pure append-only
	// audit trail (AppendPriceHistoryItem/Variant UPDATE the prior row's
	// ends_at, and item deletion DELETEs rows), NOT inert to checkout
	// (ResolveCurrentPrice consults an open price_history row BEFORE items'
	// synced price, so it can override it), and — the reason it doesn't
	// simply join adminTables — an ever-growing ledger with no natural
	// ceiling, unlike every current-state table in that list. Resolved by
	// NOT syncing the table at all: invalidateStalePriceHistoryOnSync (the
	// post-apply step at the end of ApplyAdmin) closes every locally-open
	// price_history row for a synced item/variant on the next admin bundle
	// that actually changes (ApplyAdmin only runs when the primary's admin
	// fingerprint moves — sync_admin.go's `!Unchanged` check — not
	// literally every poll; a primary-side price edit always moves it,
	// since items/item_variants are themselves admin tables), so a
	// satellite can never keep charging a stale override once the primary
	// has moved the underlying price. Guarded by
	// scripts/ci/guard-price-history-sync.sh (every SQL write to this table
	// must sit in an explicitly allowlisted function). Still open, NOT
	// closed by this: the cloud SetPrice directive path is not
	// primary-gated today (ut-docs#2353), so a satellite can write its own
	// row directly and the invalidation only cleans that up on the next
	// admin bundle that changes — an unbounded window, not "next poll".
	"price_history": "ever-growing price-change ledger, never synced (ADR-0099); a satellite's stale open override is closed by invalidateStalePriceHistoryOnSync on every ApplyAdmin instead, so checkout falls through to the synced items/item_variants price",

	// Resolved classification (ut-docs#1668): correctly excluded, same
	// concurrency reasoning ut-docs#1554 gave role_permissions — a periodic
	// primary-wins dump/apply on a balance that can change between polls
	// risks clobbering a redemption made on a satellite since the last
	// pull, or reverting a spent voucher back to its old balance. Resolved
	// by NOT syncing this table at all. Instead, two mechanisms coexist
	// deliberately, not by accident (ADR-0084, ut-docs#1716):
	//
	//   1. At tender time, a replica RESERVES a redemption on the primary
	//      (POST /api/sync/vouchers/{id}/redeem, sync_vouchers.go) — a real
	//      debit of the primary's balance, run through
	//      DebitVoucherForRedemption's guarded UPDATE on the primary's own
	//      database so two tills racing for one balance serialize there.
	//   2. Later, the same sale reaches the primary the ordinary way — the
	//      sales journal (applyJournal → pos.CompleteSale) — carrying the
	//      SAME sale id the reservation was made under.
	//
	// What keeps (1) and (2) from debiting twice is the idempotency key:
	// one 'redemption' voucher_transactions row per (voucher_id, sale_id),
	// enforced by ux_voucher_tx_redemption_once (migration 012).
	// ReserveVoucherRedemption writes that row; pos.CompleteSale checks it
	// (VoucherRedemptionRecorded) before its own debit and skips a
	// redemption the reservation already applied. A reservation whose
	// tender then fails is released by the same till in the same request
	// (POST .../release) before any local sale row exists, so no journal
	// entry for it can ever follow. ut-docs#1668's own first draft had the
	// write-through WITHOUT this key and was reverted for double-debiting
	// every online redemption (round-2 review, 2026-09-07); #1668 then
	// shipped read-only, and ADR-0084 supplied the key. The offline
	// fallback is untouched: a replica that cannot reach the primary
	// validates locally and the replay force-applies as before
	// (AllowVoucherOverdraft, ut-docs#1053).
	"vouchers": "shop-wide voucher balance, runtime-mutable across tills — kept per-till; cross-till redemption is reserved live on the primary and keyed (voucher_id, sale_id) for the journal replay (ADR-0084), not a synced table",

	// ut-docs#5074: the read-only sales copy and the main till's change log.
	// The copy travels by its own feed (GET /api/sync/sales-mirror, one-way,
	// main → additional till), never in the admin bundle: a primary-wins
	// bundle with deleteMissing would wipe every additional till's copy of
	// other tills' sales, and the copy is per-till state by nature. Only
	// internal/data/sales_mirror_repo.go reads these tables
	// (guard-sales-mirror-isolation.sh); the names below are classification only.
	"mirror_sale_arrivals":       "when the previous main till applied a sale this till made (ut-docs#5777) — local copy bookkeeping, same reasoning as mirror_sales",                 // sales-mirror:allow table classification
	"mirror_sales":               "read-only copy of the shop's sales on an additional till (ut-docs#5074) — its own feed, never the admin bundle",                                    // sales-mirror:allow table classification
	"mirror_sale_lines":          "child of mirror_sales (ut-docs#5074) — same reasoning",                                                                                             // sales-mirror:allow table classification
	"mirror_sale_line_modifiers": "child of mirror_sale_lines (ut-docs#5074) — same reasoning",                                                                                        // sales-mirror:allow table classification
	"mirror_payments":            "child of mirror_sales (ut-docs#5074) — same reasoning",                                                                                             // sales-mirror:allow table classification
	"mirror_sale_charges":        "child of mirror_sales (ut-docs#5074) — same reasoning",                                                                                             // sales-mirror:allow table classification
	"mirror_sale_discounts":      "child of mirror_sales (ut-docs#5074) — same reasoning",                                                                                             // sales-mirror:allow table classification
	"mirror_sale_links":          "child of mirror_sales (ut-docs#5074) — same reasoning",                                                                                             // sales-mirror:allow table classification
	"mirror_closes":              "read-only copy of every till's day closes (ut-docs#5074) — never report_archive, never the admin bundle",                                           // sales-mirror:allow table classification
	"mirror_state":               "this till's own copy cursor/epoch/pause state (ut-docs#5074) — purely local",                                                                       // sales-mirror:allow table classification
	"sales_mirror_log":           "the main till's change log feeding the sales copy (ut-docs#5074) — main-till-local, served by its own feed",                                        // sales-mirror:allow table classification
	"sales_mirror_acks":          "the main till's per-till copy acknowledgements (ut-docs#5074) — main-till-local prune state",                                                       // sales-mirror:allow table classification
	"peer_closes":                "the additional tills' own day closes the main till relays in the sales copy (ut-docs#5074 M7) — never the admin bundle, never this till's Z chain", // sales-mirror:allow table classification
}

// FiscalPendingSignRetriesSettingsKey is the settings.key the pre-1.4.0
// fiscal-signing retry queue lived under. Duplicated from
// internal/pages/common.KeyPendingFiscalSignRetries ("fiscal.pending_sign_retries")
// rather than imported: internal/pages/common already imports internal/data
// (see internal/pages/common/barcode_conflict.go), so the reverse import
// would cycle — same constraint as data.StoreCountrySettingsKey just above
// in this package's sibling reset_archive_repo.go. Exported (rather than a
// private literal re-typed in two places) so
// TestFiscalPendingSignRetriesSettingsKeyMatchesCommon (in
// internal/pages/common) can assert the two never drift apart instead of
// each just trusting the other's copy.
const FiscalPendingSignRetriesSettingsKey = "fiscal.pending_sign_retries"

// AutoUpdateLastAttemptSettingsKey is the date THIS till last tried its
// nightly unattended update (pages.autoUpdateTick). Per-till (ut-docs#2726):
// synced shop-wide, the main till's attempt reached every replica as "already
// attempted today" and cancelled theirs. Exported so internal/pages uses the
// same literal instead of re-typing it.
const AutoUpdateLastAttemptSettingsKey = "update.auto_last_attempt"

// NightUpdateAskedSettingsKey ("true") records that THIS till asked for the
// Android permissions a night update needs (ut-docs#9054). Per-till: each
// device has its own permissions.
const NightUpdateAskedSettingsKey = "update.night_asked"

// UpdateAndroidStartedSettingsKey ("version@unix time") is the version THIS till
// ran when an Android install began, until its next start has read it. Per-till:
// each app says for itself that it was updated.
const UpdateAndroidStartedSettingsKey = "update.android_started"

// UpdateFollowAttemptedSettingsKey / UpdateFollowErrorSettingsKey are THIS
// replica's own record of following its main till's version (ut-docs#2738,
// pages.followTick): the target it last tried, and how that try ended ("" =
// staged, "applying", or "failed:<code>"). Per-till for the same reason as
// AutoUpdateLastAttemptSettingsKey: synced, one till's "already tried 1.4.0"
// would stop every other replica from trying it.
const (
	UpdateFollowAttemptedSettingsKey = "update.follow_attempted"
	UpdateFollowErrorSettingsKey     = "update.follow_error"
)

// ThemeSettingsKey is the UI theme of THIS till (ut-docs#2783): per station,
// never admin-synced — a self-order kiosk, a back-office screen and a
// cashier's till may each want their own look (product-owner decision
// 2026-09-25; most POS apps apply the theme per device). While it synced
// shop-wide, a theme picked on a joined till was silently overwritten by the
// main till's value on the next admin pull whose fingerprint moved, and the
// open page's /ui/theme-sync poll then flipped the screen back. Exported so
// internal/pages/common's KeyTheme can be asserted equal to it
// (TestThemeSettingsKeyMatchesCommon) — common already imports this package,
// so it cannot be imported the other way.
const ThemeSettingsKey = "theme"

// AppVersionSettingsKey / AppVersionFirstRunAtSettingsKey record the version
// this till last started with and when it first ran it — Settings → About's
// "installed" line (ut-docs#3091). ReleaseNotesSeenVersionSettingsKey is the
// version whose "What's new" a manager already acknowledged, so the
// after-update chip shows once. All three are per till: each till runs (and
// updates) its own binary.
const (
	AppVersionSettingsKey              = "app.version"
	AppVersionFirstRunAtSettingsKey    = "app.version_first_run_at"
	ReleaseNotesSeenVersionSettingsKey = "release_notes.seen_version"
)

// TourDoneSettingsKeyPrefix + a user id records that this user finished or
// skipped the sale-screen guided tour (ut-docs#3710), so it never starts on
// its own for them again. Classified shop-wide, like the users table it
// keys on, but written locally (no write-through — a cashier lacks the
// settings permission on the main till): a marker written on the main till
// reaches every satellite via the admin pull, one written on a satellite
// stays on that till, so the tour may be offered once per satellite.
const TourDoneSettingsKeyPrefix = "tour.done."

// DirectiveWaitSettingPrefix + a cloud directive id holds when this till first
// saw that set_catalog_image wait for its item (RFC 3339 UTC; cloudsync's 24 h
// grace, review 1220 S2). Per till, removed when the directive settles.
const DirectiveWaitSettingPrefix = "cloudsync.image_wait."

// PluginEventTriesSettingPrefix + a cloud directive id holds how often this
// till asked a plugin that was not ready for that plugin_event ("<tries>
// <first try RFC 3339 UTC>"; cloudsync's bound, independent review
// 2026-12-23 A). Per till, removed when the directive settles.
const PluginEventTriesSettingPrefix = "cloudsync.event_tries."

// TourDoneSettingsKey is the settings key for one user's finished tour.
func TourDoneSettingsKey(userID string) string {
	return TourDoneSettingsKeyPrefix + userID
}

// TillIdentityCloudIDSettingsKey is the id the cloud knows THIS till's device
// row by, kept after a joined till is promoted back to main/standalone
// (ut-docs#3307). ClearReplicaIdentity copies sync.till_id here before it
// wipes sync.*, and discovery.ReportedTillID reports it when no sync.till_id
// is set. Per till, like sync.* itself: synced, it would hand every replica
// the same id.
const TillIdentityCloudIDSettingsKey = "till_identity.cloud_id"

// TillIdentityOwnDiscoveryIDSettingsKey holds the discovery id this till
// minted itself (ClearReplicaIdentity, or the ut-docs#5897 boot repair). Its
// presence means lan_discovery.till_id is not inherited from a former main
// till. Per till ("till_identity." prefix), like TillIdentityCloudIDSettingsKey.
const TillIdentityOwnDiscoveryIDSettingsKey = "till_identity.discovery_id_own"

// TillIdentityInheritedDiscoveryIDSettingsKey holds the former main till's id
// the ut-docs#5897 boot repair replaced. Per till and kept live on a backup
// restore (db.RestoreKeepsLivePrefixes), so a restore of a pre-repair backup,
// which brings that id back into lan_discovery.till_id, is repaired again.
const TillIdentityInheritedDiscoveryIDSettingsKey = "till_identity.discovery_id_inherited"

// LANDiscoveryTillIDSettingsKey is the till's LAN discovery id: what the mDNS
// advertiser announces, what verification codes and primary proofs are signed
// with, and what the scan's "self" filter compares against
// (discovery.TillIDSettingKey aliases it; data cannot import discovery).
// Shop-wide (ShopWideSettingPrefixes), so a joined till holds its main till's
// value; ClearReplicaIdentity mints a fresh one on promote (ut-docs#5893).
const LANDiscoveryTillIDSettingsKey = "lan_discovery.till_id"

// DeviceInfoIDSettingsKey holds the stable device id the device_id_get host
// function hands a plugin holding device-info (ADR-0140, ut-docs#3862): a
// v4 UUID minted on first use and never reset — not on a marketplace
// re-pair, and never derived from or linked to marketplace.device_id. Per
// till ("till_identity." in PerTillSettingPrefixes and
// db.TillCloudIdentityPrefixes): synced, two tills would report the same id.
const DeviceInfoIDSettingsKey = "till_identity.device_info_id"

// ut-docs#5071: when a backup was last copied off THIS till (download or
// save-copy) and when its "copy a backup off" reminder clock started. Each
// till's backups are on its own disk, so both are per till.
const (
	BackupCopiedAtSettingsKey  = "backup.last_copied_at"
	BackupCopySinceSettingsKey = "backup.copy_reminder_since"
)

// BackupRetentionDaysSettingsKey is how many days of backups this till keeps
// (ut-docs#3092). Per till: each till prunes its own disk.
const BackupRetentionDaysSettingsKey = "backup.retention_days"

// PerTillSettingPrefixes are settings that belong to ONE till, never synced:
// the replica's own sync identity/cursors, its printer, its screen, its own
// end-of-day schedule (a replica Z-report would only cover local data), and
// its own fiscal-signing retry bookkeeping (ut-docs#844: tender-time state,
// never something that should sync between tills in the first place — and
// its exclusion here is what actually enforces
// pages.dropStaleFiscalSignRetryQueue's "must not linger" claim, since that
// migration only runs once at boot and can't otherwise stop a pre-1.4.0
// primary re-seeding it onto an already-migrated replica on a later sync).
// FiscalPendingSignRetriesSettingsKey is a full key, not a prefix family
// like the other four entries — strings.HasPrefix on an equal-length string
// is a true equality test, so this works as an exact match. So is
// AutoUpdateLastAttemptSettingsKey (ut-docs#2726); the auto-update schedule
// itself stays shop-wide.
//
// The marketplace entries (ut-docs#2730) are this till's own cloud identity
// (db.TillCloudIdentityPrefixes) plus the marketplace signing key it pinned on
// first sight (a synced value would let another till silently replace a
// pinned trust anchor). Syncing them made every replica heartbeat as the
// main till's device, carrying the main till's store token. Both ends
// enforce it: DumpAdmin never sends these rows and ApplyAdmin never applies
// them (a pre-fix main till still sends them). The store-level marketplace
// keys — store_id, merchant_id, telemetry_opt_in — are
// the same for every till of the shop and keep syncing; the main till
// registers each replica's own device (internal/enroll, POST
// /api/sync/cloud-device) without any credential crossing the LAN.
var PerTillSettingPrefixes = []string{
	// Review 1220 S2: when this till first saw a set_catalog_image wait for
	// its item (cloudsync's grace); each till keeps its own directive queue.
	DirectiveWaitSettingPrefix,
	// Independent review 2026-12-23 A: this till's tries of a plugin_event
	// whose plugin was not ready.
	PluginEventTriesSettingPrefix,
	BackupCopiedAtSettingsKey, BackupCopySinceSettingsKey, BackupRetentionDaysSettingsKey,
	// ut-docs#5066: this till's own off-site backup state (data.OffsiteBackup*).
	OffsiteBackupPrefix,
	// ut-docs#7947: the report feed's bookkeeping (ETag, last answer, wanted
	// and auto-installed report plugins) is this till's own. Synced, the
	// last-answer time would change a setting on every tick and the main
	// till's ETag would keep an additional till's own feed at 304.
	"reports.feed_", "reports.auto_plugins",
	// ADR-0176 (ut-docs#5366): the notices switch and the pull cursor are
	// this till's own (each device pulls and tracks read state for itself).
	"notices.",
	// ADR-0193 (ut-docs#6384): the notification centre switch is this till's own.
	"notifications.",
	// ADR-0200 (ut-docs#6559): this till's own registration state (notice
	// shown, last compared version, last cloud answer, whether its identity
	// was made automatically). NOT registration.stopped: the stop switch is
	// shop-wide (ADR-0200 decision 6, ut-docs#6618), so it syncs to every till.
	"registration.notice_", "registration.last_", "registration.auto_registered",
	// ut-docs#5068: the number floors and marker a backup restore leaves on
	// THIS till ("restore.receipt_floor", "restore.z_floor.<kind>",
	// "restore.marker"): they guard this till's own receipt/Z sequences.
	"restore.",
	// ADR-0214 D3 (ut-docs#7435): the important-plugin-setting notices raised
	// on THIS till (a local list, never reported, never synced).
	"plugins.change_notices",
	// ADR-0287: what THIS till installed, tried or was told to leave.
	"plugin_urgent.",
	// ut-docs#6538: whether THIS main till takes phone card reader pairing.
	"card_readers.phone_pairing",
	// ut-docs#6538 phase 2: the phone of its main THIS additional till used
	// last (its own picker default).
	"card_readers.relay_last_ref",
	// ADR-0266 E266-1: the Tap to Pay entry a manager chose on THIS device
	// when more than one first-party plugin offers it.
	"card_readers.tap_entry",
	// ut-docs#6955: whether THIS desktop till lets other devices on its network in.
	"lan.access",
	// ADR-0215 (ut-docs#6581, #6583): the main till's delivery settings (the
	// unmapped-line policy and the store's busy/pause state). Only the main
	// till records delivery orders and sends their signals, so no other till
	// holds or syncs them.
	"delivery.",
	// ut-docs#4947: the online order alert is for the till that records them.
	"channel_orders.",
	// ut-docs#7098: the auto-retire sweep of ghost registers runs on THIS till.
	"registers.auto_retire_", "registers.retired_auto_notice",
	// ut-docs#7098: whether THIS main till offers "Remove from the list" (default off).
	"tills.cloud_remove_enabled",
	// ADR-0234 section 11 (ut-docs#7374): whether THIS till follows the
	// cloud's main-till designation (default off; the owner switches it).
	"tills.main_handover_enabled",
	// Owner decision 2026-12-11: the unsigned-sales send mode, destination and
	// the host the manager confirmed belong to THIS till (its own outbox).
	"fiscal.unsigned_send.",
	// ut-docs#8927: the closed day THIS till's signer has not taken yet.
	"fiscal.day_close.",
	// ut-docs#9002: the cash movements THIS till still has to ask about.
	"fiscal.cash_movement.",
	// Each till's owner makes this local Power panel PIN choice independently.
	"security.power_pin",
	"sync.", "printer.", "display.", "reports.eod_", FiscalPendingSignRetriesSettingsKey, AutoUpdateLastAttemptSettingsKey,
	// ut-docs#2738: this replica's follow bookkeeping (full keys, like the
	// one above). sync.main_version, the main till's pinged version, is
	// already covered by "sync.".
	UpdateFollowAttemptedSettingsKey, UpdateFollowErrorSettingsKey,
	NightUpdateAskedSettingsKey, // ut-docs#9054
	UpdateAndroidStartedSettingsKey,
	// ut-docs#2783: this till's own theme. A full key used as a prefix, like
	// the two above; no other settings key starts with "theme".
	ThemeSettingsKey,
	// ADR-0190 (S6): marker that THIS till's theme was seeded by a shop-type
	// template (the seed itself, theme, is per till above).
	"template.",
	// ut-docs#5479: when THIS till last looked for its built-in language's
	// first-party bundle (a throttle; a replica takes the language from its main till).
	"i18n.builtin_bundle_checked",
	// The same three entries as db.TillCloudIdentityPrefixes (the join
	// snapshot's redaction; internal/db can't import this package) —
	// TestPerTillSettingsCoverTillCloudIdentity keeps them in step.
	"marketplace.device_", "marketplace.token", "marketplace.enrolled_at",
	"marketplace.public_key",
	// ut-docs#6455: where this till's payment broker calls go (the cloud
	// endpoint it enrolled against). Never rewritable by a synced bundle: a
	// replica or a forged bundle must not redirect card-payment traffic.
	"marketplace.endpoint",
	// ut-docs#4836: when THIS till paired with a my. shop (the join banner's
	// "set up as a main till" marker) — per till, never copied to a replica.
	"marketplace.paired_at",
	// ut-docs#4720: the operator's acceptance of the cloud terms is this
	// till's own (it registered under it); also in
	// db.TillCloudIdentityPrefixes so a joining replica is not handed the
	// main till's acceptance.
	"marketplace.terms_",
	// ut-docs#2792: this till's own cache of its cloud entitlement (ADR-0060
	// §4, internal/entitlement's Key* constants), rewritten with a fresh
	// last_confirmed_at on every cloud sync tick. Synced, that timestamp
	// moved the main till's admin fingerprint every tick and sent every
	// replica into a full admin re-pull + plugin check every ~2 min. A till
	// with its own store token caches from its own cloud sync; a token-less
	// replica gets the main till's cache on the vouch answer
	// (enroll.applyRelayedEntitlement, POST /api/sync/cloud-device).
	"entitlement.",
	// ut-docs#2821, ADR-0117 §2: cloud.link_tier / cloud.link_mode, written
	// by the same cacheEntitlement call (same transaction) as entitlement.*
	// above — every valid sync-response block rewrites them, even when the
	// tier itself doesn't change. Same fingerprint-churn reasoning, same
	// fix: per-till, not admin-synced. Unlike entitlement.plan there is no
	// dedicated relay to a token-less replica today — only the main till
	// dials the cloud-link socket (ADR-0117 §1), so a replica never needs
	// its own cached value.
	"cloud.link_",
	// ut-docs#2950: three families #2791 had left shop-wide only because the
	// bundle carried them. diagnostics.* is this till's own ADR-0092 support
	// session ("ordinary till-local settings", internal/diagnostics) — synced,
	// the main till's session switched a replica's on or off. cloudsync.* is
	// the hash of what THIS till last pushed to the cloud; synced, every main
	// till snapshot moved the admin fingerprint (the #2792 churn). install.*
	// is this machine's one-time OS provisioning marker (internal/app).
	"diagnostics.", "cloudsync.", "install.",
	// ut-docs#3673 (ADR-0148 amendment §2): this till's last answered unpaid
	// check-in (version + local date). Already under "cloudsync." above;
	// named so it stays per-till if that family is ever narrowed. Also in
	// db.TillCloudIdentityPrefixes, so the join snapshot strips it too.
	"cloudsync.unpaid_checkin.",
	// ut-docs#2998: this till's own base-plugin install-retry queue
	// (pages/setup_base_plugins.go). Plugins install per machine; synced,
	// the main till's queue overwrote a replica's at every pull. A full key
	// used as a prefix; the rest of setup.* stays shop-wide.
	"setup.pending_base_plugins",
	// ADR-0172 §5 (ut-docs#6287): this till's own tax auto-install status
	// chip and its "declined" record. Plugins install per machine, so both
	// are per till, like the queue above.
	"setup.tax_autoinstall.",
	// ut-docs#3091: this till's running version, when it first ran it, and
	// whether its release notes were seen (AppVersionSettingsKey above).
	// "app.version" as a prefix also covers app.version_first_run_at.
	AppVersionSettingsKey, "release_notes.",
	// ut-docs#3307: this till's own kept cloud id
	// (TillIdentityCloudIDSettingsKey) — per till like sync.*, which it
	// outlives: a once-joined till promoted back to main keeps reporting the
	// sync.till_id it was known by. Synced, every replica would get the same id.
	// Also covers DeviceInfoIDSettingsKey (ADR-0140, ut-docs#3862), this
	// till's device_id_get identity.
	"till_identity.",
	// ut-docs#3200: the shop country THIS till's customers.phone_e164 was
	// computed with (CustomerPhoneE164RegionSettingsKey). Each till runs its
	// own back-fill; synced, the main till's marker would tell a replica its
	// rows were already computed for a new country when they were not.
	CustomerPhoneE164RegionSettingsKey,
	// ADR-0229 (ut-docs#7349): the hardware signing card is plugged into THIS
	// till (volume id, serial, client id, I/O mode, export record, wrong-PIN
	// counts: fiscal.signing_device.*). The trailing dot keeps the shop-wide
	// posture rows fiscal.signing_device_configured.<cc> and
	// fiscal.signing_device_failing_since.<cc> out of it.
	"fiscal.signing_device.",
}

func perTillSetting(key string) bool {
	// ut-docs#3707: the one "sync." key every till must share — the replica
	// reads the main till's receipts switch from the admin bundle.
	if key == SyncReceiptsToReplicasKey {
		return false
	}
	for _, p := range PerTillSettingPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// AdminBundle is the wire payload of GET /api/sync/admin.
type AdminBundle struct {
	Tables map[string][]map[string]any `json:"tables"`
	// PluginSnapshots (ut-docs#3697): the main till's plugin-owned
	// snapshot values, replaced wholesale on a replica. Additive and
	// omitempty: a till with no snapshots sends and fingerprints exactly
	// what it did before, and an older replica ignores the field.
	PluginSnapshots []PluginSnapshotRow `json:"plugin_snapshots,omitempty"`
}

// Fingerprint identifies the bundle content: rows are ordered by PK and
// json.Marshal sorts map keys, so equal state hashes equal.
func (b AdminBundle) Fingerprint() string {
	raw, _ := json.Marshal(b.Tables)
	if len(b.PluginSnapshots) > 0 {
		snap, _ := json.Marshal(b.PluginSnapshots)
		raw = append(append(raw, "\x00plugin_snapshots\x00"...), snap...)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// DumpAdmin reads every synced table (per-till settings filtered out).
//
// ut-docs#1368: the scan only runs when sync_admin_version.generation has
// moved since the cached bundle was built — otherwise the cached bundle is
// returned as-is, and none of the admin tables are touched. See ensureCached
// for the generation-ordering and mutex reasoning shared with AdminFingerprint.
//
// Callers get the cached bundle's row maps, not copies — the handler only
// encodes it. The outer Tables map is a fresh shallow copy so a caller that
// adds/removes a table entry can't corrupt what the next poll is served.
func (r *SyncAdminRepo) DumpAdmin(ctx context.Context) (AdminBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, bundle, err := r.ensureCached(ctx)
	if err != nil {
		return AdminBundle{}, err
	}
	return bundle.shallowCopy(), nil
}

// AdminFingerprint is the cheap half of an admin-sync poll (ut-docs#1368
// follow-up): on a cache hit it costs one single-row SELECT and a field
// read — no table scan, no JSON marshal, no SHA-256. Before this method
// existed, the HTTP handler always called DumpAdmin (cheap after the
// generation-cache fix) and THEN bundle.Fingerprint() unconditionally on
// the result — which still re-marshaled and re-hashed the whole bundle on
// every single poll, measured at ~25ms against a ~25ms pre-fix scan: the
// generation cache alone only removed the DB-scan half of the per-poll
// cost, not the marshal+hash half the card also asked for. The handler now
// calls this FIRST; DumpAdmin is only called when the caller's `?have=`
// doesn't match this value, and that second call then hits the same cache
// this call just populated (or served from), so it never re-scans either.
func (r *SyncAdminRepo) AdminFingerprint(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	fp, _, err := r.ensureCached(ctx)
	return fp, err
}

// ensureCached is the shared core of DumpAdmin and AdminFingerprint. Caller
// must hold r.mu. Returns the bundle's fingerprint and content for the
// CURRENT generation, computing and caching both together on a miss so a
// fingerprint-only caller and a bundle caller converge on one scan instead
// of each hashing or scanning independently.
//
// The generation is read BEFORE the scan, never after: a write committing
// between the two then leaves the cache keyed on the OLDER generation (one
// redundant rescan next poll), whereas reading it after could key a
// pre-write scan on the post-write generation and serve stale rows until
// the next unrelated change. The mutex is held across the scan on purpose:
// concurrent replica polls on a cache miss share one scan instead of each
// running their own.
func (r *SyncAdminRepo) ensureCached(ctx context.Context) (fp string, bundle AdminBundle, err error) {
	gen, tracked := r.adminGeneration(ctx)
	if tracked && r.cacheValid && r.cacheGen == gen {
		return r.cacheFP, r.cache, nil
	}
	bundle, err = r.scanAdmin(ctx)
	if err != nil {
		return "", AdminBundle{}, err
	}
	fp = bundle.Fingerprint()
	if tracked {
		r.cache, r.cacheGen, r.cacheFP, r.cacheValid = bundle, gen, fp, true
	} else {
		// No counter row to key on (a hand-edited DB — migrations always
		// seed it): never cache, or a later call would hit on the same
		// "no row" reading and serve stale content forever.
		r.cacheValid = false
	}
	return fp, bundle, nil
}

// AdminGeneration is the cheap change marker on its own (one single-row
// SELECT): the main-till link (ADR-0114 §2) polls it to nudge linked tills
// the moment any admin table — users, roles and PINs included (#2731) —
// changes, however it was written. tracked is false when the counter row is
// missing.
func (r *SyncAdminRepo) AdminGeneration(ctx context.Context) (gen int64, tracked bool) {
	return r.adminGeneration(ctx)
}

// adminGeneration reads the cheap change marker. tracked is false when the
// row is missing, which callers treat as "always rescan" — never an error,
// so a damaged counter can't take the whole sync path down.
func (r *SyncAdminRepo) adminGeneration(ctx context.Context) (gen int64, tracked bool) {
	err := r.db.QueryRowContext(ctx, `SELECT generation FROM sync_admin_version WHERE id = 1`).Scan(&gen)
	if err != nil {
		if err != sql.ErrNoRows {
			logging.L().Warnf("sync admin: read sync_admin_version failed, falling back to a full scan: %v", err)
		}
		return 0, false
	}
	return gen, true
}

func (b AdminBundle) shallowCopy() AdminBundle {
	out := AdminBundle{Tables: make(map[string][]map[string]any, len(b.Tables)), PluginSnapshots: b.PluginSnapshots}
	for k, v := range b.Tables {
		out.Tables[k] = v
	}
	return out
}

// scanAdmin is the full read DumpAdmin caches: every synced table, in
// adminTables order, per-till/plugin-local rows filtered and skip/redact
// columns dropped.
func (r *SyncAdminRepo) scanAdmin(ctx context.Context) (AdminBundle, error) {
	bundle := AdminBundle{Tables: map[string][]map[string]any{}}
	for _, t := range adminTables {
		rows, err := r.db.QueryContext(ctx,
			`SELECT * FROM `+t.name+` ORDER BY `+strings.Join(t.pk, ", "))
		if err != nil {
			return AdminBundle{}, fmt.Errorf("dump %s: %w", t.name, err)
		}
		recs, err := scanGeneric(rows)
		rows.Close()
		if err != nil {
			return AdminBundle{}, fmt.Errorf("dump %s: %w", t.name, err)
		}
		if t.name == "settings" {
			kept := recs[:0]
			for _, rec := range recs {
				if !perTillSetting(fmt.Sprint(rec["key"])) {
					kept = append(kept, rec)
				}
			}
			recs = kept
		}
		if t.name == "plugin_settings" {
			kept := recs[:0]
			for _, rec := range recs {
				if fmt.Sprint(rec["scope"]) == "global" {
					kept = append(kept, rec)
				}
			}
			recs = kept
		}
		if t.name == "item_images" {
			kept := recs[:0]
			for _, rec := range recs {
				if fmt.Sprint(rec["role"]) == "thumbnail" {
					kept = append(kept, rec)
				}
			}
			recs = kept
		}
		if t.name == "plugin_storage" {
			// ut-docs#1670: only FiscalRegisterDEPluginID's fiscal_register:
			// namespace syncs — every other plugin's private KV state must
			// never leave this till at all, and neither must a DIFFERENT
			// plugin's row that happens to share the same key prefix.
			kept := recs[:0]
			for _, rec := range recs {
				if fmt.Sprint(rec["plugin_id"]) == FiscalRegisterDEPluginID &&
					strings.HasPrefix(fmt.Sprint(rec["key"]), FiscalRegisterDEKeyPrefix) {
					kept = append(kept, rec)
				}
			}
			recs = kept
		}
		for _, c := range t.skipCols {
			for _, rec := range recs {
				delete(rec, c)
			}
		}
		for _, c := range t.redactCols {
			for _, rec := range recs {
				delete(rec, c)
			}
		}
		bundle.Tables[t.name] = recs
	}
	snaps, err := listSnapshots(ctx, r.db)
	if err != nil {
		return AdminBundle{}, err
	}
	bundle.PluginSnapshots = snaps
	return bundle, nil
}

// AdminApplyResult reports what a committed ApplyAdminWithResult changed
// that a caller outside the data layer must act on.
type AdminApplyResult struct {
	// ErasedCustomerIDs are the customers this apply pruned — hard-deleted,
	// or newly retired as an anonymous shell — because the primary no longer
	// has them, i.e. a GDPR erasure there. Sample-data customers
	// (is_sample_data = 1) are excluded: the primary's "Remove sample data"
	// also deletes them, and that is not an erasure (ut-docs#3435). A
	// customer already retired by an earlier pull is not reported again.
	// The sync pull publishes customer.erased for each (ut-docs#3435).
	ErasedCustomerIDs []string
	// ChangedUserIDs are the users already on this till whose sign-in
	// changed under this apply: pin_hash, is_active or role differ from the
	// bundle, or the bundle no longer has the user (ut-docs#2758, ADR-0115
	// §3 amendment). A display-name or username change is not listed, and a
	// row the bundle creates is not a change to any session. The pages layer
	// revokes these users' sessions on this till when the setting
	// sync.user_change_nudge is on. Ids only, never a hash.
	ChangedUserIDs []string
}

// ApplyAdminWithResult makes this till's admin state match the bundle, in
// one transaction: first delete rows the primary no longer has (children
// first; sales-referenced rows fall back to is_active=0), then upsert
// everything. Tables absent from the bundle are left untouched. The result
// is only meaningful when err is nil (the transaction committed).
//
// Refuses with ErrNotReplica, writing nothing, when this till has no
// sync.primary_url (checked inside the transaction, so a concurrent promote
// always wins; ut-docs#5896).
func (r *SyncAdminRepo) ApplyAdminWithResult(ctx context.Context, bundle AdminBundle) (AdminApplyResult, error) {
	var res AdminApplyResult
	if err := r.applyAdmin(ctx, bundle, &res); err != nil {
		return AdminApplyResult{}, err
	}
	return res, nil
}

func (r *SyncAdminRepo) applyAdmin(ctx context.Context, bundle AdminBundle, res *AdminApplyResult) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("apply admin: %w", err)
	}
	defer tx.Rollback()

	// ut-docs#5896: the pull tick read sync.primary_url before its HTTP round
	// trip and asset sync. A promote (ClearReplicaIdentity) that commits in
	// between must win: the bundle carries the OLD main till's shop-wide
	// lan_discovery.till_id and till.name. The DB uses _txlock=immediate, so
	// this read is serialised against promote's tx; either promote committed
	// first (blank: refuse) or this apply commits first (promote then
	// overwrites).
	if err := requireReplica(ctx, tx); err != nil {
		return fmt.Errorf("apply admin: %w", err)
	}

	// ut-docs#7247 / ADR-0063 amendment 1: a payee row never lands active or
	// with a PIN, and no row flips to or from payee through a bundle.
	payeeFlips, err := sanitizeBundlePayees(ctx, tx, &bundle)
	if err != nil {
		return err
	}
	// Owner 2026-12-13: an item photo this till took and has not yet handed
	// to the main is neither pruned nor replaced by the pull.
	if err := dropPendingItemPhotos(ctx, tx, &bundle); err != nil {
		return err
	}

	// ut-docs#1589 (found in #1554's own review): permission_actions and
	// BUILT-IN roles are migration-seeded catalog rows nothing in this
	// codebase ever DELETEs (additive-only). A replica one release ahead of
	// its primary has extra role/action rows the primary's dump doesn't
	// mention at all, and unconditionally pruning them was silently
	// destroying that skew state with no warning — so both stay exempt from
	// the generic deleteMissing, the same shape as settings' own exemption
	// below.
	//
	// ADR-0128 §6 (ut-docs#3165) revisited that assumption the day custom
	// roles arrived: an origin='cloud' role IS deleted at runtime — by a
	// delete_role directive on the main till — so a local cloud role the
	// bundle no longer carries is pruned (pruneCloudRoles, below: its
	// role_permissions rows first, then the roles row). Built-in roles keep
	// the never-prune rule. users.role has no FK onto roles, and the main
	// till refuses delete_role while any user holds the role, so the same
	// bundle's users table has already moved every holder; a satellite-only
	// holder (never expected) keeps a role string that grants nothing.
	//
	// role_permissions needs a narrower rule, not the same blanket skip: it
	// DOES have a real, frequent same-version write path — a manager
	// revoking or granting a permission from the matrix editor
	// (AuthRepo.SetRolePermission) — and #1554 depends on the prune phase to
	// heal a *locally fabricated* grant (a row a satellite wrote for a
	// role/action the primary already knows about, but has no matching row
	// for): blanket-exempting role_permissions the way settings is exempted
	// would let that fabricated grant survive forever, silently more
	// permissive than the primary — the opposite of #1554's fail-closed
	// intent, and a real regression a first draft of this fix introduced
	// (caught in this fix's own review). A *revoked* grant is safe either
	// way: SetRolePermission always upserts (INSERT ... ON CONFLICT DO
	// UPDATE SET granted = excluded.granted), so a revoke sets granted=0 on
	// an existing row rather than deleting it — that row stays in the
	// primary's dump and phase 2 below overwrites it with the primary's
	// value regardless of what phase 1 does. So the only rows that need
	// protecting here are ones referencing a role or action the primary's
	// CURRENT dump doesn't know about at all — real version skew, not
	// drift — and those are safe to protect without weakening #1554,
	// because the primary literally cannot have an opinion on a grant for a
	// role/action it doesn't know exists yet. The one exception (ADR-0128
	// §6): a grant row of a local cloud role that is about to be pruned is
	// never spared — whatever its action — or the roles DELETE would hit
	// role_permissions' REFERENCES roles(role) (foreign keys are on) and
	// abort the whole ApplyAdmin, so this satellite would stop receiving
	// every admin change.
	knownRoles := map[string]bool{}
	for _, rec := range bundle.Tables["roles"] {
		knownRoles[fmt.Sprint(rec["role"])] = true
	}
	knownActions := map[string]bool{}
	for _, rec := range bundle.Tables["permission_actions"] {
		knownActions[fmt.Sprint(rec["action"])] = true
	}
	var prunedCloudRoles map[string]bool
	// A roles table with no rows can't come from a healthy primary (the
	// built-in roles are always seeded), so it is never read as "every
	// custom role was deleted" (#3165 review).
	if recs, ok := bundle.Tables["roles"]; ok && len(recs) > 0 {
		if prunedCloudRoles, err = cloudRolesMissingFrom(ctx, tx, knownRoles); err != nil {
			return err
		}
	}
	rolePermissionSkew := func(rec map[string]any) bool {
		role := fmt.Sprint(rec["role"])
		if prunedCloudRoles[role] {
			return false
		}
		return !knownRoles[role] || !knownActions[fmt.Sprint(rec["action"])]
	}

	// ut-docs#2758: who's sign-in changes under this apply, read before the
	// prune and upsert rewrite the rows.
	if res.ChangedUserIDs, err = changedUserSignIns(ctx, tx, bundle.Tables["users"], bundle.Tables["users"] != nil, payeeFlips); err != nil {
		return err
	}

	// Phase 1 — deletes, children first, so UNIQUE collisions (e.g. a
	// replica-local item holding a SKU the primary now uses) clear before
	// the upserts land.
	for i := len(adminTables) - 1; i >= 0; i-- {
		t := adminTables[i]
		recs, ok := bundle.Tables[t.name]
		if !ok {
			continue
		}
		// settings are never pruned: the app only ever upserts them, and a
		// key a newer replica writes that the primary doesn't know must not
		// be wiped on every pull (version skew). plugin_settings does its own
		// scoped replace in applyPluginSettings — the generic prune would
		// wipe this till's register/user-scoped rows (absent from the bundle).
		// plugin_storage does its own scoped replace in
		// applyFiscalRegisterStorage (ut-docs#1670) for the same reason —
		// the bundle only ever carries fiscal_register: rows, so the generic
		// prune would wipe every OTHER plugin's private storage on this till.
		if t.name == "roles" {
			if err := pruneCloudRoles(ctx, tx, prunedCloudRoles); err != nil {
				return err
			}
			continue
		}
		if t.name == "settings" || t.name == "plugin_settings" ||
			t.name == "plugin_storage" || t.name == "permission_actions" {
			continue
		}
		var skipPrune func(map[string]any) bool
		if t.name == "role_permissions" {
			skipPrune = rolePermissionSkew
		}
		if t.name == "item_images" {
			// Only thumbnail rows travel, so only they may be pruned: a
			// replica's gallery/variant rows are the gallery fetcher's.
			skipPrune = func(rec map[string]any) bool {
				var role string
				var pending int
				err := tx.QueryRowContext(ctx, `SELECT role, EXISTS(SELECT 1 FROM item_photo_outbox o WHERE o.item_id = item_images.item_id)
				  FROM item_images WHERE id = ?`, rec["id"]).Scan(&role, &pending)
				return err != nil || role != "thumbnail" || pending == 1
			}
		}
		if t.name == "users" {
			// A payee that a payout row names is the legal record of who was
			// paid: never pruned (ADR-0063 amendment 1, ERA 1996 s.27J).
			skipPrune = func(rec map[string]any) bool {
				id := fmt.Sprint(rec["id"])
				return payeeFlips[id] || payeeNamedByLedger(ctx, tx, id)
			}
		}
		// Snapshot sample-data customers before the prune deletes them: the
		// primary's "Remove sample data" drops those too, and that is not a
		// GDPR erasure (ut-docs#3435).
		var sampleCustomers map[string]bool
		if t.name == "customers" {
			if sampleCustomers, err = sampleCustomerIDs(ctx, tx); err != nil {
				return err
			}
		}
		pruned, err := deleteMissing(ctx, tx, t, recs, skipPrune)
		if err != nil {
			return err
		}
		if t.name == "users" {
			if err := retireKeptPayees(ctx, tx, recs); err != nil {
				return err
			}
		}
		if t.name == "customers" {
			for _, id := range pruned {
				if sid := fmt.Sprint(id); !sampleCustomers[sid] {
					res.ErasedCustomerIDs = append(res.ErasedCustomerIDs, sid)
				}
			}
		}
	}

	// Phase 2 — upserts in FK order.
	var appliedSettingKeys []string // run through the write hooks after commit (ut-docs#8214)
	for _, t := range adminTables {
		recs, ok := bundle.Tables[t.name]
		if !ok {
			continue
		}
		if t.name == "plugin_settings" {
			if err := applyPluginSettings(ctx, tx, t, recs); err != nil {
				return err
			}
			continue
		}
		if t.name == "plugin_storage" {
			if err := applyFiscalRegisterStorage(ctx, tx, t, recs); err != nil {
				return err
			}
			continue
		}
		cols, err := tableColumns(ctx, tx, t.name)
		if err != nil {
			return err
		}
		// ut-docs#1369: upsertRows batches this table's rows into chunked
		// multi-row statements instead of one exec per row — the two
		// per-row adjustments below (settings/country_settings) still run
		// first, over the same recs slice, exactly as before; only the
		// final write is batched.
		toApply := recs
		if t.name == "settings" || t.name == "country_settings" || t.name == "promotions" {
			toApply = make([]map[string]any, 0, len(recs))
			for _, rec := range recs {
				if t.name == "settings" && perTillSetting(fmt.Sprint(rec["key"])) {
					continue // defense in depth: never let a primary write per-till keys
				}
				if t.name == "promotions" {
					// ut-docs#5590: an older main till can still send a promo
					// whose customer_id names a customer that no longer exists
					// (migration 097 repaired it here, and the customers table
					// above no longer holds it). Raw, that fails the whole apply
					// with FOREIGN KEY 787. Apply it the way 097 repairs it:
					// unlinked AND inactive, never just unlinked (NULL means
					// "any customer"). customers sync before promotions, so a
					// customer arriving in this bundle is already present.
					if cid, ok := rec["customer_id"]; ok && cid != nil {
						var one int
						err := tx.QueryRowContext(ctx, `SELECT 1 FROM customers WHERE id = ?`, fmt.Sprint(cid)).Scan(&one)
						if errors.Is(err, sql.ErrNoRows) {
							rec["customer_id"] = nil
							rec["is_active"] = 0
						} else if err != nil {
							return fmt.Errorf("apply promotions: check customer: %w", err)
						}
					}
				}
				if t.name == "country_settings" {
					// ut-docs#1669: upsertRows below writes archive_min_days
					// raw, bypassing CountrySettingsRepo.Upsert()'s own
					// ADR-0040 floor check entirely — clamp it here so a
					// rolled-back or buggy primary can never push a
					// satellite below the retention floor via sync (defense
					// in depth, same shape as the per-till-setting skip just
					// above). Only touch it when the bundle actually carries
					// the column — leave a genuinely absent column (an older
					// primary's schema) alone, same as resolveUpsertRow's
					// own "column the primary doesn't know" case.
					if v, ok := rec["archive_min_days"]; ok && syncedDays(v) < GlobalArchiveMinDays {
						rec["archive_min_days"] = GlobalArchiveMinDays
					}
					// ADR-0124 §1 (ut-docs#3169): the same raw-write
					// bypass, for shadow_customer_documents — a primary
					// may tighten a market, never loosen one whose
					// compiled default is "forbidden". Same "only when
					// the bundle carries the column" rule; an older
					// primary's bundle leaves it alone, and the read-time
					// floor (BuiltinShadowDocumentsForbidden) still
					// covers that case.
					if _, ok := rec["shadow_customer_documents"]; ok && BuiltinShadowDocumentsForbidden(fmt.Sprint(rec["code"])) {
						rec["shadow_customer_documents"] = shadowDocumentsForbidden
					}
				}
				toApply = append(toApply, rec)
			}
		}
		if err := upsertRows(ctx, tx, t, cols, toApply); err != nil {
			return fmt.Errorf("apply %s: %w", t.name, err)
		}
		if t.name == "settings" {
			for _, rec := range toApply {
				appliedSettingKeys = append(appliedSettingKeys, fmt.Sprint(rec["key"]))
			}
		}
	}

	// ut-docs#3697: the primary's plugin snapshots replace this till's. A
	// replica never writes one itself, so an absent section means the
	// primary holds none.
	if err := replacePluginSnapshots(ctx, tx, bundle.PluginSnapshots, time.Now().UTC()); err != nil {
		return fmt.Errorf("apply plugin snapshots: %w", err)
	}

	if err := backfillCodelessSyncedVariants(ctx, tx); err != nil {
		return fmt.Errorf("backfill codeless synced variants: %w", err)
	}
	if err := invalidateStalePriceHistoryOnSync(ctx, tx); err != nil {
		return fmt.Errorf("invalidate stale price_history: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	// The settings rows above bypass SettingsRepo, so its in-process caches
	// are dropped here: a pulled barcode symbology set must take effect on
	// the next scan, not at the next restart (ut-docs#2979).
	invalidateBarcodeSymbologyCache(r.db)
	// The same raw write skips the per-key write hooks too (ut-docs#8214).
	for _, k := range appliedSettingKeys {
		runSettingWriteHook(k)
	}
	return nil
}

// cloudRolesMissingFrom lists this till's origin='cloud' roles whose key
// is not in known (the bundle's roles) — the ones ApplyAdmin prunes
// (ADR-0128 §6).
func cloudRolesMissingFrom(ctx context.Context, tx *sql.Tx, known map[string]bool) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT role FROM roles WHERE origin = 'cloud'`)
	if err != nil {
		return nil, fmt.Errorf("prune roles: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, fmt.Errorf("prune roles: %w", err)
		}
		if !known[role] {
			out[role] = true
		}
	}
	return out, rows.Err()
}

// pruneCloudRoles deletes each listed cloud role, children first: its
// role_permissions rows (deleteMissing already removed the ones the bundle
// carries a role_permissions table for; this also covers a bundle without
// one), then the roles row. Never a built-in row.
func pruneCloudRoles(ctx context.Context, tx *sql.Tx, roles map[string]bool) error {
	keys := make([]string, 0, len(roles))
	for role := range roles {
		keys = append(keys, role)
	}
	sort.Strings(keys)
	for _, role := range keys {
		if _, err := tx.ExecContext(ctx, `DELETE FROM role_permissions WHERE role = ?`, role); err != nil {
			return fmt.Errorf("prune cloud role %s grants: %w", role, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM roles WHERE role = ? AND origin = 'cloud'`, role); err != nil {
			return fmt.Errorf("prune cloud role %s: %w", role, err)
		}
		logging.L().Infof("sync pull: pruned custom role %s (deleted on the main till)", role)
	}
	return nil
}

// invalidateStalePriceHistoryOnSync is ADR-0099 Decision 2 (ut-docs#2348,
// resolving ut-docs#1671): price_history stays out of adminTables — it is
// an ever-growing ledger of every price change a shop ever made, and
// dumping it whole on every poll (the only mechanism DumpAdmin/ApplyAdmin
// have) has no natural ceiling, unlike every current-state table in that
// list. A satellite doesn't need the history anyway; it only needs to
// never keep trusting a stale open override once the primary has moved
// the underlying price — which is exactly what happens otherwise, because
// POSRepo.ResolveCurrentPrice / lookupPriceHistory prefer an open
// price_history row (ends_at IS NULL) over the freshly-synced
// items.base_price / item_variants.price, and nothing ever revisits that
// row. So instead of syncing the table itself, every admin-bundle apply
// closes any locally-open price_history row for an item/variant this
// bundle just synced. DumpAdmin sends the FULL items/item_variants tables
// (not incremental) whenever it sends them at all, so for a complete
// bundle "every id now in items/item_variants" IS the bundle's contents —
// there is no narrower per-id targeting to preserve. (A bundle from an
// older primary that omits one of these tables entirely just means Phase
// 1/2 skip it above; this step still closes every open row against
// whatever items/item_variants already hold locally, which is the safe
// direction — it can only ever remove a stale override, never introduce
// one.)
//
// Deliberately closes ANY open row, not only a currently-active one
// (starts_at <= now) — a future-dated open row would otherwise activate
// later with no sync guaranteed to run at that moment, reopening the exact
// divergence this exists to close (an earlier draft of the ADR scoped it
// to active rows only and was corrected on review). A row that already
// closed (ends_at in the past) is inert to every reader and is left alone.
// CURRENT_TIMESTAMP here is the satellite's own clock, consistent with how
// starts_at/ends_at are already compared everywhere else on this table.
//
// Same precedent as backfillCodelessSyncedVariants just above: runs
// unconditionally at the end of every ApplyAdmin, same transaction,
// set-based (two statements, no per-row loop). It does NOT close the
// cloud-directive write path — a satellite can still receive an ungated
// SetPrice directive (internal/pages/cloudsync_wire.go, ut-docs#2353) and
// write its own row directly; this only cleans that up on the next
// admin bundle that actually changes (sync_admin.go's `!Unchanged`
// check gates whether ApplyAdmin runs at all) — an unbounded window on a
// steady-state shop whose admin state never moves again, not literally
// "the next poll".
func invalidateStalePriceHistoryOnSync(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE price_history SET ends_at = CURRENT_TIMESTAMP
 WHERE ends_at IS NULL AND item_id IN (SELECT id FROM items)`); err != nil {
		return fmt.Errorf("invalidate stale item price_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE price_history SET ends_at = CURRENT_TIMESTAMP
 WHERE ends_at IS NULL AND variant_id IN (SELECT id FROM item_variants)`); err != nil {
		return fmt.Errorf("invalidate stale variant price_history: %w", err)
	}
	return nil
}

// backfillCodelessSyncedVariants is ut-docs#2230's defense against the
// second variant-write path found while fixing that card: execUpsertBatch
// (upsertRows' own writer, above) is a fully generic column-copy engine
// shared by every table in adminTables, and — like the country_settings
// special-case just above already concedes for ADR-0040's floor — it
// bypasses every table's own domain rules, sku generation included. A
// primary that is itself still behind on ut-docs#1900 or on this exact fix
// (028_backfill_codeless_variant_skus.sql, applied locally on every till
// including the primary at its own next boot) can hand a satellite a
// genuinely codeless item_variants row this way — active, no barcode, no
// sku — even though the satellite's own local copy of 028 already ran once
// at boot and has nothing left of its own to catch. Same failure class as
// ut-docs#1459: generate-and-surface, not hide.
//
// Runs unconditionally at the end of every ApplyAdmin (not only when the
// bundle happens to mention item_variants) and is a single indexed-friendly
// scan when there is nothing to do. Mirrors 028's own scope and SKU
// convention exactly (active, no barcode, blank/NULL sku;
// generatedVariantSKU(), same "VAR-" + 8 uppercase hex chars) so a variant
// fixed here is indistinguishable from one the migration or CreateVariant
// itself fixed — and reuses generatedVariantSKU() directly since this file
// lives in the same package.
//
// Stable across repeated polls: item_variants.sku is a sticky column
// (stickyNonBlankCols, ut-docs#2246), so when the primary is still sending a
// blank sku on the NEXT pull the generic upsert above keeps the code handed
// out here, and since ut-docs#2875 doesn't rewrite the row at all. It can
// never go back to being genuinely codeless, which is the correctness
// property this guards.
//
// Also catches a revived retire-mangled sku (ut-docs#2273): deleteMissing's
// FK-blocked retire-in-place rewrites item_variants.sku to "<sku>~<id>" — a
// non-blank value — on retire, and stripRetireMangle (which undoes that same
// mangle for every OTHER reader) is never applied here. Without this extra
// clause, ut-docs#2246's sticky COALESCE on this column would treat a
// revived row's local mangled sku as "real" and freeze it in place forever
// once a version-skewed primary sends a blank sku for the same id, instead
// of this function generating a fresh, real-looking one the same way it
// already does for a genuinely blank sku. The `v.sku LIKE '%~' || v.id`
// match mirrors the exact suffix shape the retire-in-place CASE above
// produces. Same ambiguity stripRetireMangle's own doc comment already
// accepts (a real value that happens to end in "~"+its own id is
// indistinguishable from a mangle) — here that risk is a persisted
// overwrite rather than a display-only misread, but item_variants.id is
// always a generated uuid.NewString(), never user-chosen, so a real sku
// coinciding with "~"+its own row's UUID is not a reachable case.
func backfillCodelessSyncedVariants(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
SELECT v.id
FROM item_variants v
WHERE v.is_active = 1
  AND (v.sku IS NULL OR TRIM(v.sku) = '' OR v.sku LIKE '%~' || v.id)
  AND NOT EXISTS (SELECT 1 FROM variant_barcodes b WHERE b.variant_id = v.id)`)
	if err != nil {
		return fmt.Errorf("find codeless synced variants: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan codeless synced variant id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	for _, id := range ids {
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			_, err = tx.ExecContext(ctx, `UPDATE item_variants SET sku = ? WHERE id = ?`, generatedVariantSKU(), id)
			if err == nil || !isUniqueViolation(err) {
				break
			}
		}
		if err != nil {
			return fmt.Errorf("assign sku to synced variant %s: %w", id, err)
		}
	}
	return nil
}

// applyPluginSettings replaces this till's GLOBAL plugin settings with the
// primary's, for exactly the plugins the bundle mentions. Register/user-scoped
// rows never travel and are never touched, and a replica-only plugin (one the
// primary doesn't have) keeps its local global settings. Rows for plugins not
// installed on this till are skipped — plugin_settings FKs plugins, and
// replicas install plugins from the marketplace themselves; the rows land on
// the pull after the install. A scoped diff per plugin (not the generic
// prune): it propagates key deletion within a plugin without seeing per-till
// rows, which are absent from the bundle by design, and leaves unchanged
// rows untouched (ut-docs#3312).
//
// Defensive dedupe (ut-docs#807): a primary that hasn't yet applied
// migration 053's ux_plugin_settings_global index (e.g. still running an
// older release, or mid-upgrade) can still hand this a bundle carrying two
// global rows for the same (plugin_id, key) — the schema-level backstop
// only stops a NEW duplicate from forming on a till that already has the
// index, it does nothing to sanitize what an un-upgraded primary sends.
// Without dedupeGlobalPluginSettings, the second row's insert below hits
// that same index on THIS (already-upgraded) till and aborts the entire
// admin-bundle apply — not just plugin_settings, but catalog, users, tax
// codes, payment methods and the till roster too, on every pull, until the
// primary itself is fixed. Deduping here turns that shop-wide outage into
// a self-healing collapse: the loser is dropped, the winner applies, and
// the primary's own next migration/repair (052) is what actually cleans up
// its source data — this is just refusing to import a primary's bug.
func applyPluginSettings(ctx context.Context, tx *sql.Tx, t adminTable, recs []map[string]any) error {
	recs = dedupeGlobalPluginSettings(recs)
	installed := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM plugins`)
	if err != nil {
		return fmt.Errorf("apply plugin_settings: %w", err)
	}
	ids, err := scanGenericCols(rows, []string{"id"})
	rows.Close()
	if err != nil {
		return fmt.Errorf("apply plugin_settings: %w", err)
	}
	for _, rec := range ids {
		installed[fmt.Sprint(rec["id"])] = true
	}

	// ut-docs#3312: delete only the local global rows the bundle no longer
	// carries as-is, then let upsertRows' conditional upsert (#2875) skip
	// the unchanged rest. A blanket delete-then-insert fired the DELETE and
	// INSERT sync_admin_version triggers for every row on every apply. A
	// row is kept only when the bundle has the same (id, key) for its
	// plugin: a missing key propagates the deletion, and a same-key row
	// with another id (#807) is cleared so the insert can't collide with
	// ux_plugin_settings_global.
	keep := map[string]map[string]bool{}
	for _, rec := range recs {
		pid := fmt.Sprint(rec["plugin_id"])
		if keep[pid] == nil {
			keep[pid] = map[string]bool{}
		}
		if fmt.Sprint(rec["scope"]) == "global" {
			keep[pid][fmt.Sprint(rec["id"])+"\x1f"+fmt.Sprint(rec["key"])] = true
		}
	}
	for pid, want := range keep {
		rows, err := tx.QueryContext(ctx,
			`SELECT id, key FROM plugin_settings WHERE scope = 'global' AND plugin_id = ?`, pid)
		if err != nil {
			return fmt.Errorf("apply plugin_settings: %w", err)
		}
		local, err := scanGenericCols(rows, []string{"id", "key"})
		rows.Close()
		if err != nil {
			return fmt.Errorf("apply plugin_settings: %w", err)
		}
		for _, l := range local {
			if want[fmt.Sprint(l["id"])+"\x1f"+fmt.Sprint(l["key"])] {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM plugin_settings WHERE id = ?`, l["id"]); err != nil {
				return fmt.Errorf("apply plugin_settings: %w", err)
			}
		}
	}

	cols, err := tableColumns(ctx, tx, t.name)
	if err != nil {
		return err
	}
	// ut-docs#1369 review (finding 1): batch this loop's writes the same way
	// ApplyAdmin's generic phase-2 path does, instead of one exec per row
	// per row — a shop with many installed plugins each carrying many
	// global settings keys hits this path on every admin pull exactly like
	// the generic tables the card was filed against.
	toApply := make([]map[string]any, 0, len(recs))
	for _, rec := range recs {
		if !installed[fmt.Sprint(rec["plugin_id"])] {
			continue
		}
		if fmt.Sprint(rec["scope"]) != "global" {
			continue // defense in depth: a primary must never write per-till scopes
		}
		toApply = append(toApply, rec)
	}
	if err := upsertRows(ctx, tx, t, cols, toApply); err != nil {
		return fmt.Errorf("apply plugin_settings: %w", err)
	}
	return nil
}

// applyFiscalRegisterStorage replaces this till's fiscal_register:-prefixed
// plugin_storage rows — for FiscalRegisterDEPluginID specifically — with the
// primary's copy (ut-docs#1670). A scoped diff (missing keys deleted, the
// rest upserted only when changed — ut-docs#3312), scoped by BOTH
// plugin_id and key prefix — never touches a row under any other plugin_id,
// or any other key, for any plugin: the scoped SELECT and DELETE are the only
// thing standing between this and wiping another plugin's private storage
// (or broadcasting it to every satellite via the dump side), so it must
// never be loosened to match on prefix alone or anything table-wide.
// FiscalRegisterDEKeyPrefix ("fiscal_register:") is a fixed compile-time
// constant with no '%'/'_' characters, so the LIKE pattern below needs no
// ESCAPE clause. Same shape as applyPluginSettings just above: a scoped
// diff stands in for deleteMissing because the
// generic path can't safely reason about a bundle that is deliberately a
// subset of the table.
func applyFiscalRegisterStorage(ctx context.Context, tx *sql.Tx, t adminTable, recs []map[string]any) error {
	cols, err := tableColumns(ctx, tx, t.name)
	if err != nil {
		return err
	}
	// ut-docs#1369 review (finding 1): this was the sharpest un-batched
	// survivor — a blanket DELETE followed by one INSERT per surviving row,
	// on every admin pull, over an unbounded fiscal-register keyspace. Same
	// batching swap as applyPluginSettings just above.
	toApply := make([]map[string]any, 0, len(recs))
	for _, rec := range recs {
		if fmt.Sprint(rec["plugin_id"]) != FiscalRegisterDEPluginID ||
			!strings.HasPrefix(fmt.Sprint(rec["key"]), FiscalRegisterDEKeyPrefix) {
			continue // defense in depth: mirrors applyPluginSettings' own scope re-check
		}
		toApply = append(toApply, rec)
	}
	// ut-docs#3312: delete only the keys the bundle no longer carries; the
	// conditional upsert below (#2875) leaves unchanged rows alone, so an
	// identical bundle fires no sync_admin_version trigger. A row written
	// locally by PluginRepo.StorageSet holds a BLOB and the bundle carries
	// TEXT, so that row is rewritten once (as TEXT, same bytes) and is
	// stable after that. StorageGet reads either; don't add a CAST.
	want := make(map[string]bool, len(toApply))
	for _, rec := range toApply {
		want[fmt.Sprint(rec["key"])] = true
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT key FROM plugin_storage WHERE plugin_id = ? AND key LIKE ?`,
		FiscalRegisterDEPluginID, FiscalRegisterDEKeyPrefix+"%")
	if err != nil {
		return fmt.Errorf("apply plugin_storage (fiscal register): %w", err)
	}
	local, err := scanGenericCols(rows, []string{"key"})
	rows.Close()
	if err != nil {
		return fmt.Errorf("apply plugin_storage (fiscal register): %w", err)
	}
	for _, l := range local {
		if want[fmt.Sprint(l["key"])] {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM plugin_storage WHERE plugin_id = ? AND key = ?`,
			FiscalRegisterDEPluginID, l["key"]); err != nil {
			return fmt.Errorf("apply plugin_storage (fiscal register): %w", err)
		}
	}
	if err := upsertRows(ctx, tx, t, cols, toApply); err != nil {
		return fmt.Errorf("apply plugin_storage (fiscal register): %w", err)
	}
	return nil
}

// dedupeGlobalPluginSettings keeps one winning row per (plugin_id, key)
// among scope='global' bundle rows, dropping the rest before they ever
// reach an INSERT. Non-global rows pass through untouched — scope='global'
// rows are the only ones with a real uniqueness constraint on (plugin_id,
// key) (ux_plugin_settings_global, migration 053); register/user-scoped
// rows are additionally distinguished by scope_id, so deduping them the
// same way would wrongly conflate distinct rows. See applyPluginSettings's
// comment for why this exists at all.
//
// A drop is logged (not silent): converting a loud whole-bundle-abort
// failure into a quiet one otherwise leaves no signal anywhere that a
// primary is shipping duplicate rows — an operator/support engineer would
// have no way to notice until the primary's own migration 052 repairs it,
// same reasoning deleteMissing's own Warnf (below) already applies to a
// row it can't prune.
func dedupeGlobalPluginSettings(recs []map[string]any) []map[string]any {
	winners := map[string]map[string]any{}
	order := make([]string, 0, len(recs))
	out := make([]map[string]any, 0, len(recs))
	for _, rec := range recs {
		if fmt.Sprint(rec["scope"]) != "global" {
			out = append(out, rec)
			continue
		}
		k := fmt.Sprint(rec["plugin_id"]) + "\x1f" + fmt.Sprint(rec["key"])
		cur, seen := winners[k]
		if !seen {
			order = append(order, k)
			winners[k] = rec
			continue
		}
		if pluginSettingWins(rec, cur) {
			logging.L().Warnf("sync pull: dropping stale duplicate global plugin_settings row id=%v for plugin_id=%v key=%v (keeping id=%v) — the primary is shipping duplicates, likely running pre-migration-053",
				cur["id"], rec["plugin_id"], rec["key"], rec["id"])
			winners[k] = rec
		} else {
			logging.L().Warnf("sync pull: dropping stale duplicate global plugin_settings row id=%v for plugin_id=%v key=%v (keeping id=%v) — the primary is shipping duplicates, likely running pre-migration-053",
				rec["id"], rec["plugin_id"], rec["key"], cur["id"])
		}
	}
	for _, k := range order {
		out = append(out, winners[k])
	}
	return out
}

// pluginSettingWins reports whether candidate should replace incumbent as
// the surviving row for one (plugin_id, key) pair, mirroring migration
// 052's own tiebreak so a replica applying a duplicate-carrying bundle
// converges on the same winner the primary's own repair migration would
// pick: newer updated_at wins; a tie (updated_at collides at
// second-resolution) breaks on id, both TEXT columns compared the same
// lexicographic way SQL's ORDER BY does for them.
func pluginSettingWins(candidate, incumbent map[string]any) bool {
	cu, iu := fmt.Sprint(candidate["updated_at"]), fmt.Sprint(incumbent["updated_at"])
	if cu != iu {
		return cu > iu
	}
	return fmt.Sprint(candidate["id"]) > fmt.Sprint(incumbent["id"])
}

// pkOf renders a composite key for set membership.
func pkOf(t adminTable, rec map[string]any) string {
	parts := make([]string, len(t.pk))
	for i, c := range t.pk {
		parts[i] = fmt.Sprint(rec[c])
	}
	return strings.Join(parts, "\x1f")
}

// divergencePruneTables names every adminTable that made the same
// transition: UNSYNCED (so a satellite could freely create its own local
// row) to synced-and-gated-primary-only. A shop that already had a
// satellite-created row from before its fix will have it pruned on its very
// first post-upgrade pull — see adminTables' own top comment for the full
// trace, and logSatelliteDivergencePrune below. Every OTHER adminTable
// prunes routinely (that's what sync is for), so this map is deliberately
// scoped to just the tables that made this exact transition: a warning here
// signals pre-existing divergence worth a shop owner's attention, not
// everyday sync noise.
var divergencePruneTables = map[string]string{
	"registers":             "ut-docs#1590",
	"stock_locations":       "ut-docs#1590",
	"item_modifier_groups":  "ut-docs#1667",
	"item_modifier_options": "ut-docs#1667",
}

// logSatelliteDivergencePrune notes when deleteMissing successfully prunes
// (hard-deletes or retires in place) a row from one of divergencePruneTables.
// INFO, not WARN (ut-docs#2798): the prune is the designed clean-up working,
// not a problem — a WARN lands in the cloud's "Attention needed" list.
func logSatelliteDivergencePrune(t adminTable, args []any, action string) {
	card, ok := divergencePruneTables[t.name]
	if !ok {
		return
	}
	logging.L().Infof("sync pull: pruned pre-existing satellite-local %s row %v (%s) — see %s: a row created directly on a satellite before that fix is expected to disappear on the first sync after upgrading", t.name, args, action, card)
}

// sampleCustomerIDs returns the ids of this till's sample-data (demo)
// customers, so applyAdmin can tell a sample-data removal on the primary
// apart from a GDPR erasure (ut-docs#3435).
func sampleCustomerIDs(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM customers WHERE is_sample_data = 1`)
	if err != nil {
		return nil, fmt.Errorf("list sample customers: %w", err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list sample customers: %w", err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list sample customers: %w", err)
	}
	return ids, nil
}

// deleteMissing prunes rows this table's PK set no longer includes in the
// bundle. skipPrune, if non-nil, is consulted for each row that would
// otherwise be pruned and additionally protects it when it returns true —
// role_permissions uses this (ut-docs#1589) to distinguish "the primary's
// current dump doesn't know this row's role/action at all" (version skew;
// must NOT prune) from "the primary knows both but has no matching grant
// row" (real same-version drift; must still prune, or a satellite-local
// grant survives forever — see ApplyAdmin's own comment for why this
// distinction matters).
func deleteMissing(ctx context.Context, tx *sql.Tx, t adminTable, recs []map[string]any, skipPrune func(rec map[string]any) bool) ([]any, error) {
	var pruned []any
	keep := make(map[string]bool, len(recs))
	for _, rec := range recs {
		keep[pkOf(t, rec)] = true
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT `+strings.Join(t.pk, ", ")+` FROM `+t.name)
	if err != nil {
		return nil, fmt.Errorf("prune %s: %w", t.name, err)
	}
	existing, err := scanGenericCols(rows, t.pk)
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("prune %s: %w", t.name, err)
	}
	for _, rec := range existing {
		if keep[pkOf(t, rec)] {
			continue
		}
		if skipPrune != nil && skipPrune(rec) {
			continue
		}
		where := make([]string, len(t.pk))
		args := make([]any, len(t.pk))
		for i, c := range t.pk {
			where[i] = c + " = ?"
			args[i] = rec[c]
		}
		_, err := tx.ExecContext(ctx,
			`DELETE FROM `+t.name+` WHERE `+strings.Join(where, " AND "), args...)
		if err == nil {
			logSatelliteDivergencePrune(t, args, "hard-deleted, no history")
			pruned = append(pruned, args[0])
			if t.onPrune != nil {
				if herr := t.onPrune(ctx, tx, args[0]); herr != nil {
					return nil, fmt.Errorf("prune %s: %w", t.name, herr)
				}
			}
			continue
		}
		// FK-blocked (row referenced by local sales history): retire it in
		// place — deactivate, and release its UNIQUE values (sku, username,
		// …) so the primary's row can still upsert. The CASE keeps the
		// mangle idempotent across pulls, and `pending` skips a row that is
		// already retired: an UPDATE that rewrites the same values still
		// fires the version triggers, refreshing every open sale screen on
		// every pull (ut-docs#2875).
		if t.hasIsActive || len(t.unique) > 0 || len(t.scrubOnRetire) > 0 {
			var sets, pending []string
			scrubbed := map[string]bool{}
			for _, s := range t.scrubOnRetire {
				scrubbed[s.col] = true
				sets = append(sets, s.col+" = "+s.val)
				pending = append(pending, s.col+" IS NOT "+s.val)
			}
			if t.hasIsActive {
				col := t.activeCol
				if col == "" {
					col = "is_active"
				}
				sets = append(sets, col+" = 0")
				pending = append(pending, col+" IS NOT 0")
			}
			pk := t.pk[0]
			for _, c := range t.unique {
				if scrubbed[c] {
					continue
				}
				sets = append(sets, fmt.Sprintf(
					"%s = CASE WHEN %s LIKE '%%~' || %s THEN %s ELSE %s || '~' || %s END",
					c, c, pk, c, c, pk))
				pending = append(pending, fmt.Sprintf("NOT (%s LIKE '%%~' || %s)", c, pk))
			}
			res, derr := tx.ExecContext(ctx,
				`UPDATE `+t.name+` SET `+strings.Join(sets, ", ")+
					` WHERE `+strings.Join(where, " AND ")+` AND (`+strings.Join(pending, " OR ")+`)`,
				args...)
			if derr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					logSatelliteDivergencePrune(t, args, "retired in place, has history")
					pruned = append(pruned, args[0])
					if t.onPrune != nil {
						if herr := t.onPrune(ctx, tx, args[0]); herr != nil {
							return nil, fmt.Errorf("prune %s: %w", t.name, herr)
						}
					}
				}
				continue
			}
		}
		logging.L().Warnf("sync pull: cannot prune %s %v (kept): %v", t.name, args, err)
	}
	return pruned, nil
}

// stripRetireMangle undoes deleteMissing's uniqueness-freeing "<name>~<id>"
// suffix on an FK-blocked retire-in-place, so a mangled DB value never
// reaches a display path (ut-docs#1610). Six admin tables use the SAME
// column for identity-uniqueness and display (brands.name, tax_codes.name,
// payment_methods.name, users.username, stock_locations.name,
// registers.name); every repository reader that surfaces one of those to
// staff — including the admin listings that deliberately show retired rows
// — runs its scanned value through this before returning it.
//
// "Every reader" includes the ones that reach the column through a JOIN
// rather than a direct SELECT, which is where the first pass at this fix
// missed four (review of ut-docs#1610): ListStockLevels, GetLowStockItems,
// variantStockForExport and ListRegisterLocations all join a name in
// without an is_active filter. For stock_locations that is in fact the
// MOST likely place the mangle surfaces — a location whose prune is
// FK-blocked is blocked precisely because inventory rows reference it, and
// those are the rows those queries return. When adding a reader, the test
// is "does this value reach a person?", not "does this query name the
// table in its FROM clause?".
//
// Only strips when name ends in exactly "~"+id: an active row (or a table
// that's never mangled) is returned unchanged, even one whose real name
// contains a literal '~' or ends in some OTHER row's id. Strips exactly
// once — deleteMissing's CASE keeps the mangle idempotent across pulls, so
// a doubled suffix never exists to begin with.
func stripRetireMangle(id, name string) string {
	if id == "" {
		return name
	}
	return strings.TrimSuffix(name, "~"+id)
}

// syncedDays converts a bundle value's dynamic type to int64: int64 when
// ApplyAdmin is called directly in-process (scanGeneric's own type for an
// INTEGER column), float64 after a real wire hop (wireTrip/JSON turns every
// number into float64). Same defensive-conversion shape as bkpScanInt in
// bkp_products_repo.go, for the same reason — never assume a single Go type
// for a value that traveled through JSON.
func syncedDays(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case int:
		return int64(n)
	default:
		return 0
	}
}

// resolvedUpsertRow is one row's fully-resolved upsert shape: which columns
// actually travel (skip/redact/missing-column rules already applied, ut-docs#1369's
// upsertRows groups rows sharing an identical `names`+`sets` signature so they
// can share one multi-row statement), the SET-clause fragments for an
// ON CONFLICT UPDATE, the matching change predicates for its WHERE
// (ut-docs#2875), and the row's own bind values in `names` order.
type resolvedUpsertRow struct {
	names   []string
	sets    []string
	changed []string
	args    []any
}

// resolveUpsertRow applies upsertRows' (and, historically, the now-removed
// single-row upsertRow's) shared per-row column rules:
// a skipCols entry never travels even if the bundle carries it; a redactCols
// entry always force-writes NULL, never the bundle's value; any other column
// travels only if the bundle's row actually has it (an older/newer primary's
// schema may not). Returns a nil names slice when nothing survives — the
// caller skips the row entirely — a no-op, same as the pre-#1369 single-row
// upsertRow did for an empty column set.
func resolveUpsertRow(t adminTable, cols []string, rec map[string]any) resolvedUpsertRow {
	isPK := map[string]bool{}
	for _, c := range t.pk {
		isPK[c] = true
	}
	skip := map[string]bool{}
	for _, c := range t.skipCols {
		skip[c] = true
	}
	redact := map[string]bool{}
	for _, c := range t.redactCols {
		redact[c] = true
	}
	sticky := map[string]bool{}
	for _, c := range t.stickyNonBlankCols {
		sticky[c] = true
	}
	var names []string
	var args []any
	var sets, changed []string
	// set records one updated column: its SET fragment and the predicate
	// that is true only when that write would change the stored value.
	// Bare column names in an upsert's WHERE are the existing row.
	set := func(c, expr string) {
		sets = append(sets, c+" = "+expr)
		changed = append(changed, c+" IS NOT "+expr)
	}
	for _, c := range cols {
		if skip[c] {
			continue // till-local column; ignore even if an older primary sends it
		}
		if redact[c] {
			// ut-docs#405: unlike skipCols, a redacted column is force-set
			// to NULL on every apply — never taken from rec (which never
			// has it anyway, DumpAdmin already stripped it) and never left
			// untouched on a row that already existed locally with a real
			// value (e.g. from a full-DB-snapshot enrolment).
			names = append(names, c)
			args = append(args, nil)
			if !isPK[c] {
				set(c, "NULL")
			}
			continue
		}
		v, ok := rec[c]
		if !ok {
			continue // column the primary doesn't know (newer replica schema)
		}
		names = append(names, c)
		args = append(args, v)
		if !isPK[c] {
			if sticky[c] {
				// A blank incoming value leaves the existing local value
				// untouched; a real one still overwrites — see
				// stickyNonBlankCols' own doc comment.
				set(c, "COALESCE(NULLIF(excluded."+c+", ''), "+c+")")
			} else {
				set(c, "excluded."+c)
			}
		}
	}
	return resolvedUpsertRow{names: names, sets: sets, changed: changed, args: args}
}

// maxBatchPlaceholders bounds how many bound parameters one multi-row
// upsertRows statement carries (rows-in-chunk * columns-in-signature).
// ut-docs#1369 review (finding 3): measured directly against this repo's
// actual driver (modernc.org/sqlite v1.58.0) rather than assumed — a single
// statement with 32,764 bound parameters succeeds; 40,000 fails with "too
// many SQL variables" (SQLite's SQLITE_MAX_VARIABLE_NUMBER, 32766 by
// default on a modern build). 4000 leaves a wide safety margin below that
// measured ceiling — comfortably clear even if a future driver/SQLite
// build ships a much lower compile-time limit than today's default — while
// still capturing most of the real win: the widest adminTable (`items`,
// 19 columns) chunks at ~210 rows instead of the historical 1 (or an
// overly-conservative earlier draft's 26), so a large catalog needs
// single-digit statements per pull instead of one per row. The
// divide-and-floor-at-1 below just means a pathologically wide table
// (500+ columns; none exists today) still works, one row at a time,
// instead of erroring.
const maxBatchPlaceholders = 4000

// upsertBatch is one multi-row statement's worth of identically-shaped
// rows — the unit buildUpsertBatches groups recs into and upsertRows then
// executes one-for-one.
type upsertBatch struct {
	names   []string
	sets    []string
	changed []string
	rows    [][]any
}

// buildUpsertBatches groups recs by resolveUpsertRow's exact column
// signature rather than assuming uniformity: within one bundle every row of
// a table normally resolves identically (one scan of one schema), but a
// rolling upgrade can hand ApplyAdmin a primary whose dump has a different
// column set for the same table, and grouping preserves each row's original
// per-row semantics exactly — only the number of statements changes, not
// what any single row writes. Within one signature's group, row order
// follows first-appearance in recs; across DIFFERENT signatures, groups are
// emitted in first-seen-signature order, which does not generally preserve
// recs' original interleaving (a mixed-signature bundle can apply its rows
// out of original order across groups) — harmless in the normal uniform
// case, and only reachable at all during a rolling upgrade; see
// TestBuildUpsertBatches_DifferingColumnSetsGetSeparateGroups.
//
// Splits each group into maxBatchPlaceholders-safe chunks. Pure and DB-free
// by design, so the grouping/chunking behaviour is unit-testable without a
// database.
func buildUpsertBatches(t adminTable, cols []string, recs []map[string]any) []upsertBatch {
	type group struct {
		names   []string
		sets    []string
		changed []string
		rows    [][]any
	}
	groups := map[string]*group{}
	var order []string
	for _, rec := range recs {
		rr := resolveUpsertRow(t, cols, rec)
		if len(rr.names) == 0 {
			continue
		}
		sig := strings.Join(rr.names, "\x1f")
		g, ok := groups[sig]
		if !ok {
			g = &group{names: rr.names, sets: rr.sets, changed: rr.changed}
			groups[sig] = g
			order = append(order, sig)
		}
		g.rows = append(g.rows, rr.args)
	}

	var batches []upsertBatch
	for _, sig := range order {
		g := groups[sig]
		chunkRows := maxBatchPlaceholders / len(g.names)
		if chunkRows < 1 {
			chunkRows = 1
		}
		for start := 0; start < len(g.rows); start += chunkRows {
			end := start + chunkRows
			if end > len(g.rows) {
				end = len(g.rows)
			}
			batches = append(batches, upsertBatch{names: g.names, sets: g.sets, changed: g.changed, rows: g.rows[start:end]})
		}
	}
	return batches
}

// upsertRows is ApplyAdmin's phase-2 batching path (ut-docs#1369): before
// this, every row of every synced table was its own INSERT ... ON CONFLICT
// statement, so a bundle with tens of thousands of byte-identical rows (one
// unrelated price edit bumps the whole bundle's generation, ut-docs#1368)
// replayed that many round trips on every replica's poll. DumpAdmin's own
// change-marker (ut-docs#1368) is a coarse, whole-bundle generation counter,
// not a per-row change signal, so there is no cheap way to skip re-applying
// an unchanged row — this instead cuts the cost of applying every row by
// batching same-shaped rows into chunked multi-row statements (via
// buildUpsertBatches, above), without changing what gets written or the
// wire/bundle format.
func upsertRows(ctx context.Context, tx *sql.Tx, t adminTable, cols []string, recs []map[string]any) error {
	for _, b := range buildUpsertBatches(t, cols, recs) {
		if err := execUpsertBatch(ctx, tx, t, b); err != nil {
			return err
		}
	}
	return nil
}

// execUpsertBatch issues one multi-row INSERT ... ON CONFLICT statement for
// rows that all share the same resolved names/sets (see upsertRows).
//
// ut-docs#2875: the DO UPDATE only fires for a row whose values would
// change. SQLite runs AFTER UPDATE triggers even for an identical rewrite,
// so without the WHERE every re-applied row bumped sync_admin_version and
// sell_screen_version, and every replica's open sale screen refreshed its
// tile grid for an unrelated admin write on the main till.
func execUpsertBatch(ctx context.Context, tx *sql.Tx, t adminTable, b upsertBatch) error {
	names, sets := b.names, b.sets
	rowPH := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ") + ")"
	placeholders := make([]string, len(b.rows))
	args := make([]any, 0, len(b.rows)*len(names))
	for i, row := range b.rows {
		placeholders[i] = rowPH
		args = append(args, row...)
	}
	q := `INSERT INTO ` + t.name + ` (` + strings.Join(names, ", ") + `) VALUES ` +
		strings.Join(placeholders, ", ") + ` ON CONFLICT (` + strings.Join(t.pk, ", ") + `) DO `
	if len(sets) == 0 {
		q += `NOTHING`
	} else {
		q += `UPDATE SET ` + strings.Join(sets, ", ") + ` WHERE ` + strings.Join(b.changed, " OR ")
	}
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

// tableColumns lists a table's live columns (SELECT * with LIMIT 0).
func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+table+` LIMIT 0`)
	if err != nil {
		return nil, fmt.Errorf("columns of %s: %w", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("columns of %s: %w", table, err)
	}
	return cols, nil
}

func scanGeneric(rows *sql.Rows) ([]map[string]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	return scanGenericCols(rows, cols)
}

// scanGenericCols reads rows into maps; []byte becomes string so the JSON
// payload carries text, not base64.
func scanGenericCols(rows *sql.Rows, cols []string) ([]map[string]any, error) {
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		rec := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				rec[c] = string(b)
			} else {
				rec[c] = vals[i]
			}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// SettingScopeKind is where a settings key belongs (ut-docs#2791): to one
// till, to the whole shop, or -- a key nobody classified yet -- neither.
type SettingScopeKind int

const (
	// SettingUnclassified is a key in neither list. The main till refuses
	// it on POST /api/sync/settings/apply, and
	// TestSettingScope_EveryUsedKeyIsClassified fails on any key the code
	// uses that lands here.
	SettingUnclassified SettingScopeKind = iota
	// SettingPerTill is a PerTillSettingPrefixes key: saved on the till it
	// was changed on, never synced.
	SettingPerTill
	// SettingShopWide is a ShopWideSettingPrefixes key: the same for every
	// till of the shop, carried main -> additional tills by the admin
	// bundle. An additional till writes it through to the main till
	// (pages/settings_sync_proxy.go) rather than locally, where the next
	// admin pull would silently overwrite it.
	SettingShopWide
)

// ShopWideSettingPrefixes are the settings key families that are the same
// for every till of one shop (ut-docs#2791). Like PerTillSettingPrefixes, an
// entry is a prefix; a full key works as an exact match. It does NOT change
// what the admin bundle carries -- DumpAdmin/ApplyAdmin still sync every key
// that is not per-till -- it only names, for the write-through, which keys
// an additional till must send to its main till. PerTillSettingPrefixes
// wins where both match (reports.eod_* under reports.,
// fiscal.pending_sign_retries under fiscal.).
var ShopWideSettingPrefixes = []string{
	// ADR-0200 decision 6 (ut-docs#6618): "Send usage facts" off is for the
	// whole shop, so every till follows the main till's switch.
	"registration.stopped",
	// Whether the optional stock-location address is shown and saved
	// (ut-docs#7469): stock_locations sync whole-row from the main till, so
	// the switch is the shop's, the same on every till.
	"locations.address_enabled",
	// ut-docs#7941: whether the till asks "who did it?" when an item is
	// added is the shop's choice, the same on every till.
	"sell.ask_staff",
	// ut-docs#8120: whether a cashier may add a customer is the shop's choice.
	"customers.cashier_quick_add",
	// Delivery service state and unmapped-line policy are the shop's
	// choice, the same on every till (ut-docs#6988).
	"delivery.",
	// Shop identity, money, tax, locale and trading rules.
	"store.", "shop.", "sale.", "pos.", "payments.", "invoice.", "receipt.",
	// Fiscal posture and override state (fiscal.pending_sign_retries is
	// per-till, above).
	"fiscal.",
	// The read-only sales copy's shop switch, epoch, window and caps
	// (ut-docs#5074): set on the main till, carried to every till so each
	// additional till knows whether to copy (sync.sales_mirror_off, the
	// per-till kill switch, is under "sync." above).
	"sales_mirror.",
	// ut-docs#3707: the main till's receipts-to-replicas switch (exact key,
	// carved out of the per-till "sync." family in perTillSetting).
	SyncReceiptsToReplicasKey,
	// ut-docs#7416: whether the main till wants the acting operator's PIN
	// on /api/sync/users/apply -- the shop's security posture. It travels
	// in the admin bundle so a promoted till keeps it; only the main till
	// reads it.
	"users.apply_elevation_required",
	// ut-docs#7417: whether the main till re-checks PIN uniqueness from a
	// sealed new PIN; the replica reads its mirror to decide to seal.
	"users.apply_pin_recheck",
	// ut-docs#7905: whether the main till wants the holder's PIN on
	// /api/sync/settings/apply; same posture and bundle rule as the users
	// switch above, only the main till reads it.
	"settings.apply_elevation_required",
	// Kiosk behaviour, the idle-lock policy, shop-wide report options
	// (reports.eod_* is per-till), auto-update schedule, setup state.
	"kiosk.", "auth.", "reports.", "update.", "setup.",
	// Barcode handling (data/barcode_settings.go).
	BarcodeEnabledSymbologiesKey, CatalogImportBarcodeFromSKUDefaultKey,
	// Pre-pack unit price on shelf labels (data/catalog_settings.go).
	CatalogPrePackUnitPriceEnabledKey,
	// The setup-seeded gift voucher item, retired by the first import that
	// brings its own (ut-docs#4399): catalogue state, like the item.
	SeededGiftVoucherItemKey, seededGiftVoucherItemNameKey,
	// The store-level marketplace keys (see PerTillSettingPrefixes' own
	// comment). Listed key by key: a new marketplace.* key must be
	// classified on purpose, since most of that family is per-till.
	"marketplace.store_id", "marketplace.merchant_id",
	"marketplace.telemetry_opt_in",
	// ADR-0258: the owner's opt-in for a free shop to upload its provider key to the
	// cloud. One answer for the whole shop, not per till.
	"cloud.provider_key_upload_optin",
	// ADR-0260: a payment plugin's legacy credential-source key
	// (payments.<provider>.credential_source) is shop-wide through the
	// "payments." family above; no provider is named here.
	// Reviewed in ut-docs#2950 and kept shop-wide (diagnostics.*,
	// cloudsync.* and install.* moved to PerTillSettingPrefixes then):
	// - till.name is the main till's name; a replica's own is sync.till_name.
	// - menu.restored_keys restores hidden Menu tiles for the shop, like
	//   the plugins that hid them.
	// - lan_discovery.till_id on a replica IS the main till's discovery id,
	//   which only a primary advertises; a pre-#2722 replica's re-discovery
	//   uses it as its hint (discovery.PrimaryWatch.rediscover).
	// Under fiscal. above, also kept: fiscal.tse_provisioning_state
	// (ADR-0053 provisions one TSE per store, from the main till's wizard).
	"till.name",
	"menu.",
	"lan_discovery.",
	// ut-docs#3710: tour.done.<user id> — per user, and users are shop-wide.
	"tour.",
}

// SettingScope classifies a settings key. Per-till wins over shop-wide.
func SettingScope(key string) SettingScopeKind {
	if key == "" {
		return SettingUnclassified
	}
	if perTillSetting(key) {
		return SettingPerTill
	}
	for _, p := range ShopWideSettingPrefixes {
		if strings.HasPrefix(key, p) {
			return SettingShopWide
		}
	}
	return SettingUnclassified
}

// isRemovedPayeeRec reports whether an incoming users record is a payee the
// main till removed: the stored username is exactly "payee:~<id>", the marker
// IsRemovedPayee reads (never the display name, ut-docs#7319).
func isRemovedPayeeRec(rec map[string]any) bool {
	return fmt.Sprint(rec["role"]) == PayeeRole && fmt.Sprint(rec["username"]) == removedPayeeUsername(fmt.Sprint(rec["id"]))
}

// sanitizeBundlePayees makes the users table of an incoming admin bundle safe
// for payee rows: an incoming payee row is forced inactive and PIN-less, and a
// row whose local counterpart has the other kind (payee vs not) is dropped, so
// no bundle turns a worker into a login or a login into a payee.
func sanitizeBundlePayees(ctx context.Context, tx *sql.Tx, bundle *AdminBundle) (map[string]bool, error) {
	flips := map[string]bool{}
	recs, ok := bundle.Tables["users"]
	if !ok {
		return flips, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, role = 'payee' FROM users`)
	if err != nil {
		return nil, fmt.Errorf("sanitize payees: %w", err)
	}
	local := map[string]bool{}
	for rows.Next() {
		var id string
		var isPayee bool
		if err := rows.Scan(&id, &isPayee); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sanitize payees: %w", err)
		}
		local[id] = isPayee
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sanitize payees: %w", err)
	}
	// A payee the main till removed (anonymised in place) is dropped from the
	// bundle unless this till's own payouts name it (ADR-0063 Amendment 1,
	// ut-docs#7320); the prune then deletes any copy held here. A read error
	// aborts the apply: neither a wrong delete nor a shell.
	named := map[string]bool{}
	for _, rec := range recs {
		if !isRemovedPayeeRec(rec) {
			continue
		}
		id := fmt.Sprint(rec["id"])
		if _, done := named[id]; done {
			continue
		}
		n, err := ledgerNamesID(ctx, tx, id)
		if err != nil {
			return nil, fmt.Errorf("sanitize payees: %w", err)
		}
		named[id] = n
	}
	out := make([]map[string]any, 0, len(recs))
	for _, rec := range recs {
		in := fmt.Sprint(rec["role"]) == PayeeRole
		if had, exists := local[fmt.Sprint(rec["id"])]; exists && had != in {
			flips[fmt.Sprint(rec["id"])] = true // keep the local row as it is
			continue
		}
		if in && isRemovedPayeeRec(rec) && !named[fmt.Sprint(rec["id"])] {
			continue
		}
		if in {
			cp := make(map[string]any, len(rec))
			for k, v := range rec {
				cp[k] = v
			}
			cp["is_active"] = int64(0)
			cp["pin_hash"] = nil
			rec = cp
		}
		out = append(out, rec)
	}
	tables := make(map[string][]map[string]any, len(bundle.Tables))
	for k, v := range bundle.Tables {
		tables[k] = v
	}
	tables["users"] = out
	bundle.Tables = tables
	return flips, nil
}

// payeeNamedByLedger reports whether id is a payee row that a payout row
// (live or archived) names.
func payeeNamedByLedger(ctx context.Context, tx *sql.Tx, id string) bool {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users u WHERE u.id = ? AND u.role = 'payee' AND (
		EXISTS (SELECT 1 FROM worker_allocations w WHERE w.cashier_id = u.id) OR
		EXISTS (SELECT 1 FROM worker_allocations_archive a WHERE a.cashier_id = u.id))`, id).Scan(&n)
	return err != nil || n > 0 // on a read error keep the row
}

// retireKeptPayees handles every payee row the bundle does not carry and the
// prune left in place. That is a row a payout (live or archived) names (the
// main till removed it, or never had it) and, only for a crafted or corrupt
// bundle where a local payee's id arrives as a non-payee user, an unpaid local
// payee. Each one gets the "~<id>" release mangle (if it has none yet), so the
// row stays as history, is out of this till's payout list, frees its key for
// the bundle's rows, and can be removed on this till (ADR-0063 amendment 1,
// "Payouts are per till"). Each is also marked in payee_kept_local: a follower
// may Remove only marked rows, because a retired row the bundle carries comes
// back with the next pull. A mark for an id the bundle carries is cleared.
// Idempotent; the id match is exact (no LIKE wildcards).
func retireKeptPayees(ctx context.Context, tx *sql.Tx, recs []map[string]any) error {
	inBundle := make(map[string]bool, len(recs))
	for _, rec := range recs {
		inBundle[fmt.Sprint(rec["id"])] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, username FROM users WHERE role = 'payee'`)
	if err != nil {
		return fmt.Errorf("retire kept payees: %w", err)
	}
	type kept struct {
		id      string
		retired bool
	}
	var local []kept
	for rows.Next() {
		var id, username string
		if err := rows.Scan(&id, &username); err != nil {
			rows.Close()
			return fmt.Errorf("retire kept payees: %w", err)
		}
		if !inBundle[id] {
			local = append(local, kept{id: id, retired: stripRetireMangle(id, username) != username})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("retire kept payees: %w", err)
	}
	for _, k := range local {
		if !k.retired {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET username = username || '~' || id WHERE id = ?`, k.id); err != nil {
				return fmt.Errorf("retire kept payee: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO payee_kept_local(user_id) VALUES (?)`, k.id); err != nil {
			return fmt.Errorf("mark kept payee: %w", err)
		}
	}
	// Marks for ids the bundle carries, or whose row is gone, are stale.
	if _, err := tx.ExecContext(ctx, `DELETE FROM payee_kept_local WHERE user_id NOT IN (SELECT id FROM users WHERE role = 'payee')`); err != nil {
		return fmt.Errorf("clear kept payee marks: %w", err)
	}
	marks, err := tx.QueryContext(ctx, `SELECT user_id FROM payee_kept_local`)
	if err != nil {
		return fmt.Errorf("read kept payee marks: %w", err)
	}
	var stale []string
	for marks.Next() {
		var id string
		if err := marks.Scan(&id); err != nil {
			marks.Close()
			return fmt.Errorf("read kept payee marks: %w", err)
		}
		if inBundle[id] {
			stale = append(stale, id)
		}
	}
	marks.Close()
	if err := marks.Err(); err != nil {
		return fmt.Errorf("read kept payee marks: %w", err)
	}
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, `DELETE FROM payee_kept_local WHERE user_id = ?`, id); err != nil {
			return fmt.Errorf("clear kept payee mark: %w", err)
		}
	}
	return nil
}

// changedUserSignIns lists the local users whose pin_hash, is_active or role
// differ from recs, or that recs no longer carries (hasUsers: the bundle
// carries the users table at all; an absent table leaves users untouched).
// Payee rows never sign in and are skipped.
func changedUserSignIns(ctx context.Context, tx *sql.Tx, recs []map[string]any, hasUsers bool, payeeFlips map[string]bool) ([]string, error) {
	if !hasUsers {
		return nil, nil
	}
	incoming := make(map[string]map[string]any, len(recs))
	for _, rec := range recs {
		incoming[fmt.Sprint(rec["id"])] = rec
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(pin_hash, ''), is_active, role FROM users WHERE role <> 'payee'`)
	if err != nil {
		return nil, fmt.Errorf("changed users: %w", err)
	}
	defer rows.Close()
	var changed []string
	for rows.Next() {
		var id, pin, role string
		var active int64
		if err := rows.Scan(&id, &pin, &active, &role); err != nil {
			return nil, fmt.Errorf("changed users: %w", err)
		}
		if payeeFlips[id] {
			continue // the local row is kept as it is
		}
		rec, ok := incoming[id]
		if !ok {
			// Removed on the main till. Only a row that can still sign in
			// counts: deleteMissing retires an FK-blocked user in place
			// (is_active = 0) and the bundle never carries it again, so an
			// inactive absent row would be "removed" on every later apply.
			if active != 0 {
				changed = append(changed, id)
			}
			continue
		}
		inPin := ""
		if v, ok := rec["pin_hash"].(string); ok {
			inPin = v
		}
		if inPin != pin || fmt.Sprint(rec["role"]) != role || recActive(rec["is_active"]) != (active != 0) {
			changed = append(changed, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("changed users: %w", err)
	}
	return changed, nil
}

// recActive reads a bundle is_active value (JSON number, bool or numeric
// string) the way the upsert stores it; an absent value is active (the
// column default).
func recActive(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return x
	case float64:
		return x != 0
	case int64:
		return x != 0
	case int:
		return x != 0
	case string:
		return x != "0" && x != ""
	}
	return fmt.Sprint(v) != "0"
}
