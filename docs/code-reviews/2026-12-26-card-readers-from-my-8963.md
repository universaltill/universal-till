# A till's card readers from my. (ut-docs#8963)

Independent review: approved by aa703ba5c828625a0 at 26df88c6cd3fdb66df54372af386c18447cf246f. A second reader, a417dd10f0d999d01, read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it, without running tests. Decision: ADR-0295 (Proposed). The cloud's switch `my_card_readers_enabled` (off, per shop) decides whether anything is sent.

## What changed

- Four messages for one till: `find_card_readers`, `add_card_reader`, `change_card_reader`, `remove_card_reader`. They do what Settings > Payments > Card readers does.
- One more report, `card_reader_setup`: the readers in order, which providers can list readers, and the last search. Sent only while the cloud asks for it.

## Risks and how they are held

| Risk | Held by |
|---|---|
| Card payments go to a reader that is not the shop's | A reader is added only when the payment provider lists it for the shop's own account at that moment. The cloud lets only the owner add, remove or choose the kiosk's reader, after a fresh sign-in. |
| A secret or an address leaves the till | The report has names and kinds only: no address, serial number, key or pairing code (test). |
| A reader is removed during a payment | Refused with the till's own reason, the same check as on the till's page. |
| The kiosk gets a terminal that needs staff | The repository refuses it; my. does not offer it. |
| A search delays the check-in | It runs in the background; a second one does not start while one runs. It never adds a reader by itself. |
| The same message arrives twice | Adding, moving and removing again change nothing. |
| It is unclear later who changed what | Each change is in the audit log with the old name and every new value. |

## Open

- Pairing that needs a code or an address belongs to the payment plugin's own settings and actions; not part of this change.
- A search result is lost when the till restarts; my. then shows no result and the search can be started again.
- The refusal text `cardreadersetup.error.gone` is new, English only.

## Checked

Failing first: `internal/cloudsync` (types unknown), `internal/pages` (did not compile without the handlers), and later the audit entry (`audit {}`).
After: the named tests of `internal/cloudsync`, `internal/pages` and `internal/i18nmeta` pass, the module builds, the core-neutral, text and plugin-settings
guards pass. The full suite was not run locally; CI runs it. Tested only against a fake provider, not with a real reader.

## After the first review

One change of a reader (name, place, kiosk) is now one transaction: all of it or nothing. A repeat writes nothing and adds no audit
row. Both with a test that failed first. Independent review of these fixes: **approved** on 27 December 2026.
