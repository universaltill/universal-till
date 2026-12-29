# Review record: regional language packs (epic ut-docs#8880)

A shop on `ar-QA` uses the installed `ar-qa` pack whatever the spelling; the
language lists show "العربية (قطر)" apart from "العربية"; the regional pack is
offered, and fetched by itself when the shop's locale asks for it. Nothing
country-specific in code, no migration. Built by a Dev agent, reviewed twice by
an independent reviewer agent on another model.

## Round one (changes required, all fixed)
1. Lists and installs cut `ar-qa` to `ar`, so the pack was never offered.
2. A regional pack hid wording the shop had saved under the base language.
3. The self-order picker showed a button for another variant of the shop's own
   language; tapping it did nothing.
4. After a switch back to the general language its pack was never fetched.

## Round two (approved after one fix in a test)
- `TestQueuedRegionalPackSetsTheCountryDefaultLocale` inserted the `QA` row that
  universal-till#3189 also creates; the insert is now an upsert.
- Probe with #3189 and main together: a new Qatar till is offered `ar-qa`,
  installs only that pack at the next look-up (up to 15 minutes) and uses it.

## Accepted
- Reset in the translation editor does nothing for a text that comes from the
  shop's base-language wording.
- A queued `pt` whose listing vanishes can still switch the shop to an installed
  `pt-br`.
- With only `pt-br` published, a country's automatic `pt` request still takes it.
- An additional till on an older version misses new wording saved under a
  regional tag until it updates.
- Shops on tags such as `en-US` now also look once a day for a regional pack.

## Tests
Every new test failed before its fix. Full `internal/pages`: 8930 passed,
1 skipped (before the test-only upsert above). config, localetag, httpx, data:
pass. `internal/plugins` as a full package timed out on an overloaded machine in
the last run (CI covers it); its locale tests pass. Not run: a real till, e2e.

Pre-flight: help topics `display` and `self-order` updated; no new keys;
screenshots unchanged (checked by the reviewer from the code).

2026-12-29: joined with main at till 0.47.0. One code conflict (`cloudsync_wire.go`: main's refusal with a
reason code, this branch's `InstalledLocale`), both kept. Pictures of the display and self-order topics
retaken in the Linux container. `TestReleaseNotesChip_ManagerOnlyIncludingOnSelfOrderTill` fails on main too
when only certain other tests run before it; not touched here.
