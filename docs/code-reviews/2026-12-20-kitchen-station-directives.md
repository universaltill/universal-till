# Review record: kitchen station directives from my. (2026-12-20)

Branch `feat/till-kitchen-station-directives`. Till half of "manage kitchen
stations from my."; the matching change is on the ut-cloud side; deploy the
cloud first, then this till release. Design: ADR-0255 (Proposed) class 3b;
precedent `create_stock_location` / `rename_stock_location` /
`set_stock_location_active` (ut-docs#3383).

## Change

- Two main-till-only directives (`mainTillOnlyTypes`):
  - `save_kitchen_station {id?, name, destination_type: printer|display|both}`
    (blank id creates, an id edits).
  - `set_kitchen_station_enabled {station_id, enabled (real boolean)}`.
- Hooks `Hooks.SaveKitchenStation` / `SetKitchenStationEnabled`
  (`internal/cloudsync/cloudsync.go`), implemented in
  `internal/pages/cloudsync_kitchen_stations.go`, wired in `buildCloudHooks`.
- Both types are in `deviceReportTypes`: after one applies, the same tick
  re-sends the device report, which carries `kitchen_stations`. They are NOT
  in `catalogTypes` (the catalogue snapshot does not carry stations).
- Report: `remoteKitchenStationsReport` now sends `{id, name,
  destination_type, enabled, has_printer}`. Additive; an older cloud ignores
  the new keys, an older till sends the old two (my. shows them as unknown).

## Safe rules

- Name trimmed, required, single-line rule (`data.CheckSingleLineName`), at
  most 100 characters (runes; the same cap as my.), unique
  case-insensitively across all stations, turned-off ones included. The
  clash is checked on a create and on an edit that really changes the name
  (trimmed, case-insensitive), so legacy duplicates made on the till page
  stay editable under their own name.
- At-least-once delivery: a create whose name an enabled station of the same
  destination already has is a no-op success; so is a redelivered create of a
  printing station that finds its own row (same name and destination,
  turned off, no printer address yet), reported as "already exists (turned
  off: choose the printer on this till, then turn it on)".
- The printer address is the shop's LAN topology and stays on the till (a
  till-local column, skipped by admin sync). It is never in a directive or
  the report; `has_printer` is a boolean. The earlier comment "destination
  type never leaves the till" is replaced: the type travels by the ADR-0255
  decision, the address does not.
- An enabled printing station with no address silently swallows tickets (see
  `kitchen_stations_page.go`). So: a printing station created from my. is
  created OFF in one INSERT (`POSRepo.CreateKitchenStationWithEnabled`), never
  created on and then turned off; turning one on, or switching an enabled
  display-only one to print, with no address is refused
  (`kitchenstations.error.printer_first`). A rename of a station that already
  prints is not refused. A display station is created on.
- Never a hard delete: "turn off" is `enabled = 0`; routing rows stay and the
  lines fall back to the default kitchen printer (`ResolveKitchenStations`).
  Already in the asked-for state, or an edit changing nothing: no write, no
  audit row.
- Writes only on the primary (`requirePrimaryDirective`); audited under the
  `system` actor, entity `kitchen_station`, actions `kitchen_station_create`,
  `_update`, `_activate`, `_deactivate` (the page's own names). Payload
  `{name, destination_type}` for create/update, `{enabled}` for on/off.
- Unknown station id: `kitchenstations.error.not_found` text plus the id.

## i18n

New English keys (code PRs add English only): `kitchenstations.error.name_invalid`,
`.name_taken`, `.name_too_long`, `.printer_first`, with `en.meta.json`
entries. Refusals are
English directive results (`httpx.T("en", ...)`), like the stock location ones.

## Mirror files

`internal/cloudsync/cloudsync.go` is listed in `scripts/ci/cloud-mirror-files.txt`
(`stock-receipt`). The change adds two hook fields and two dispatch cases; the
mirrored stock-receipt part is untouched. No other listed file is touched, the
list itself is unchanged.

cloud-mirror:none adds directive hooks only; the stock-receipt mirrored part of cloudsync.go is untouched. The matching ut-cloud change (directive types, report decode, endpoints) lands in the ut-cloud branch and deploys before this till.

## Tests

`internal/cloudsync/kitchen_stations_test.go` (dispatch, nil hooks, bad and
absent boolean, main-till-only and re-report maps),
`internal/pages/cloudsync_kitchen_stations_test.go` (create, printing
create is one write, retries of display, printer and both creates,
refusals, name cap, legacy duplicates and legacy printing stations stay
editable, edit keeps the address, print-without-address, turn on/off,
audit payloads, unknown id, routing rows survive, satellite refusal text for
create/edit/off/on, wiring), `internal/data/kitchen_stations_repo_test.go`
(`CreateKitchenStationWithEnabled`),
`cloudsync_wire_test.go` (report keys, no address in the report).

## Independent review (Fable)

0 BLOCKING, 4 SHOULD-FIX, NITs. All fixed on this branch, test first.

The first version of this record called the create "safe and idempotent".
It was not: SF-1 and SF-2 below show a crash window and a retry that failed.

SHOULD-FIX:

1. Create was two writes (insert enabled, then turn off). A crash between
   them left an enabled printing station with no address, and the retry
   then said "already exists". Fixed: one INSERT with the enabled flag
   (`CreateKitchenStationWithEnabled`; `CreateKitchenStation` keeps its
   meaning and calls it with `true`), a printing station is inserted off.
2. A redelivered `save_kitchen_station` for a printer/both station found its
   own turned-off row and failed with `name_taken`. Fixed: same name, same
   destination, turned off, prints, no address is "already exists (turned
   off: ...)" with no write and no audit. The test's one-element loop is
   replaced by retries of both the printer and the both create.
3. The edit path checked the name clash even when the name did not change,
   so legacy duplicates from the till page could not be edited. Fixed: the
   "unchanged" check runs first, the clash only when the name changes
   (trimmed, case-insensitive).
4. A pure rename of a legacy enabled printing station with no address was
   refused with `printer_first`. Fixed: refused only when the edit makes the
   station start printing (prints now, did not before, enabled, no address).

NITs: names over 100 runes are refused (new key
`kitchenstations.error.name_too_long`, English only, with meta); audit
payloads added (`{name, destination_type}`, `{enabled}`); not-found uses
`kitchenstations.error.not_found`; the satellite test asserts the refusal
text and covers turning on too.

Red/green evidence (`go test -count=1`):

- Red, tests written before the fix: `./internal/data/` build failed
  (`CreateKitchenStationWithEnabled` undefined); `-run KitchenStation
  ./internal/pages/` 7 FAIL: CreateSafeAndIdempotent (retry printer:
  name_taken), CreatePrintingIsOneWrite ("create made 2 UPDATEs after the
  insert, want 0"), AuditPayloads (empty payload), NameLengthCap (101 runes
  accepted), LegacyStationsStayEditable (unchanged duplicate: name_taken),
  RefusalsAndEdit and SetKitchenStationEnabled (not-found text).
- Red for SF-4 alone, after fixes 1-3 and the NITs: 1 FAIL,
  LegacyStationsStayEditable ("rename legacy printing station: Choose this
  station's printer on the till first").
- Green: `./internal/pages/ ./internal/cloudsync/ ./internal/data/` all ok.

## Unverified

- The till release number the cloud's minimum-version gate should name.
- Behaviour against a live cloud (no cross-repo run done here).
