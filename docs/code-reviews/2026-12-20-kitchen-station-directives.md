# Review record: kitchen station directives from my. (2026-12-20)

Branch `feat/till-kitchen-theme`. Till half of "manage kitchen stations from
my." Cloud half: `feat/cloud-kitchen-theme` (ut-cloud); deploy the cloud
first, then this till release. Design: ADR-0255 (Proposed) class 3b, owner
rule "a paid shop manages all its data in my."; precedent
`create_stock_location` / `rename_stock_location` / `set_stock_location_active`
(ut-docs#3383).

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

- Name trimmed, required, single-line rule (`data.CheckSingleLineName`),
  unique case-insensitively across all stations, turned-off ones included.
  A create whose name an enabled station of the same destination already has
  is a no-op success (at-least-once delivery).
- The printer address is the shop's LAN topology and stays on the till (a
  till-local column, skipped by admin sync). It is never in a directive or
  the report; `has_printer` is a boolean. The earlier comment "destination
  type never leaves the till" is replaced: the type travels by the ADR-0255
  decision, the address does not.
- An enabled printing station with no address silently swallows tickets (see
  `kitchen_stations_page.go`). So: a printing station created from my. is
  created OFF ("choose the printer on this till, then turn it on"); turning
  one on, or switching an enabled one to print, with no address is refused
  (`kitchenstations.error.printer_first`). A display station is created on.
- Never a hard delete: "turn off" is `enabled = 0`; routing rows stay and the
  lines fall back to the default kitchen printer (`ResolveKitchenStations`).
  Already in the asked-for state, or an edit changing nothing: no write, no
  audit row.
- Writes only on the primary (`requirePrimaryDirective`); audited under the
  `system` actor, entity `kitchen_station`, actions `kitchen_station_create`,
  `_update`, `_activate`, `_deactivate` (the page's own names).

## i18n

New English keys (code PRs add English only): `kitchenstations.error.name_invalid`,
`.name_taken`, `.printer_first`, with `en.meta.json` entries. Refusals are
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
`internal/pages/cloudsync_kitchen_stations_test.go` (create safe and
idempotent, refusals, edit keeps the address, print-without-address,
turn on/off, unknown id, routing rows survive, satellite refusal, wiring),
`cloudsync_wire_test.go` (report keys, no address in the report).

## Unverified

- The till release number the cloud's minimum-version gate should name.
- Behaviour against a live cloud (no cross-repo run done here).
