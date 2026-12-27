# This till's printers and an item's kitchen stations from my. (ut-docs#8963)

Independent review: approved by aa703ba5c828625a0 at 26df88c6cd3fdb66df54372af386c18447cf246f. A second reader, a417dd10f0d999d01, read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it, without running tests. Decision: ADR-0295 (Proposed). ut-cloud half: branch `feat/2646-my-parity`,
`docs/code-reviews/2026-12-26-printers-from-my-8963.md`; switch there: `my_printer_setup_enabled`, off.

## What changed

- Four messages: `set_printer`, `find_printers`, `set_station_printer` (each names this till) and `set_item_stations` (main till).
- Two parts of the check-in report, `printer_setup` and `item_stations`, sent only while the cloud's answer asks for them
  (`entitlement.setup_reports`).
- A refused shop setup change now carries its text key to the cloud, so my. can say it in the owner's language.

## Risks and how they are held

| Risk | Held by |
|---|---|
| The cloud makes the till write to any address, file or service | Only a private IPv4 address of another device, without a port, with a port from 9100 to 9109 or found by this till's own last search; no host name; or a known printer port (`/dev/usb/lp0` and the like). A sent address is checked in every mode. What a manager typed at the till is not judged unless the change touches it. |
| The shop's network addresses leave the till too early | Not sent until the cloud asks for them for this shop (test). The audit rows hold no address. |
| A search holds up the check-in | It runs in the background; the message is answered "started" and the result comes with the next report. |
| A failed search reads as "no printers" | State `failed` with no list; `done` with an empty list only after a search that ran. |
| A message arrives twice | The same values write nothing and add no audit row. |
| A station that prints tickets loses its printer | Refused with the till's own words. |

## Open

- The help topic for printers does not mention my. yet; it changes when the switch goes on.
- Paper stays 80 mm; pairing a Bluetooth printer stays on the till.
- Not tested with a real printer.
- A restart forgets the last search: a found printer on another port must then be searched again.
- `test_print` is answered with "not supported" here; its handler is in another branch and must be joined before the tag, or its switch stays off.
- When a release is cut, `internal/pages/testdata/shop_setup_answered.json` goes to ut-cloud `internal/claims/testdata/till_answers/<version>.json`. ut-cloud's CI fails until it is there, if the list changed.

## Checked

Failing first: `internal/cloudsync` (types unknown, no message key), `internal/pages` and `internal/entitlement` (did not compile without the new names).
After: `internal/entitlement`, the named tests of `internal/pages`, `internal/i18nmeta`, `internal/msgfmt` and `internal/notify` pass; the module builds.
`internal/cloudsync` passes except `TestChannelOrderVendoredSchemaIsCurrent`, which reads the shared ut-docs checkout; the file equals ut-docs
origin/main. The full suite was not run locally; CI runs it.

## After the first review

Fixed, each with a test that failed first: an outside address beside another mode, the port rule, the till's own address, and an
address or host name taken as a printer's name. Independent review of these fixes: **approved** on 27 December 2026.
A restart of the till forgets its last search, so a found printer on an unusual port is refused until the next search.
