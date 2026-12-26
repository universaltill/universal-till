# Review: allergen declarations on items, variants and options (ut-docs#8365)

- Date: 2026-12-24
- Scope: branch `feat/8365-allergen-declarations`: `internal/allergens`, migration `179_allergen_declaration.sql`,
  `internal/data/allergen_repo.go` and the save and sync repositories, cloud sync (snapshot, `save_item` directive,
  option report, entitlement `catalog_allergens`), LAN sync, the allergen box on the item and modifier screens, help
  topic `allergens`, `docs/data-model.md`.
- Decision: ut-docs ADR-0269 section 9, amendment 2026-12-24 (Proposed).
- **Independent review: pending.**

## The rule

NULL = not declared, `[]` = a person declared none of the listed allergens, or a list. Whatever is lost, damaged,
stale or in conflict reads not declared, never none. The words "allergen free" are never shown.

| Case | Result | Test |
|---|---|---|
| Two people edit the same record | neither is kept, the person is told | `TestAllergenConflictFallsBackToNotDeclared` |
| Cloud edit made on an old value | same, and the conflict is reported | `TestAllergenDirectiveEdit`, `TestCloudSaveItem_AllergenConflictIsReported` |
| Import, sync or proposal renames the item | cleared | `TestAllergenClearedWhenAnImportRenames` |
| New variant | not declared; the item's value is not inherited as its own | `TestAllergenNewVariantIsNotDeclared` |
| Damaged value in the database | not declared | `TestAllergenDamagedValueIsNotDeclared` |
| Saves by forms that do not know the field | kept | `TestAllergenKeptByOrdinaryEdits` |
| Replica tills | value travels; an older main till's missing key is not "none" | `TestAllergenLANSync` |

## Risks for the reviewer

- **Migration number 177 since train 2; 179 on this branch** (first 175; the lead's list of 2026-12-24). 173 to 178 belong to other branches. The runner refuses
  to boot on a file below the highest applied number, so merge only when every lower number is in main.
- `versionBefore` in the snapshot tests replaces `top-1`, which assumed migration numbers have no gap.
- The editor shows only while the cloud switch is on. The value is stored and synced either way.
- In a cloud-mastered organisation the declaration is not shared with other shops' main tills.
- The law also asks for the name of the cereal or nut; not modelled, the help says what to do instead.
- Law of countries outside the UK and the EU, and later EU amendments of Annex II: unverified.

## Tests

Red first: `undefined: Declaration`, `undefined: NewAllergenRepo`, `unknown field CatalogAllergens in struct
literal of type Block`, and for a create sent twice `res {Created:true AllergenConflict:true} stored ""`.

Screenshots: `make docs-shots` needs the Linux reference fonts and could not run on the author's Mac. The surface
record was refreshed instead: the new markup on the Catalogue and Modifiers pages is inside `{{ if .AllergensOn }}`,
off by default and in the screenshot run, so no shot changes. The panel is opened in Chromium by the browser test below.

## Independent review, 2026-12-24, and the fixes

Verdict: may ship with the switch off; the switch stays off until these are fixed. The fixes have had no second review.

| Finding | Fix | Test |
|---|---|---|
| H1 the item's green Save dropped edited allergens | every Save on the screen saves edited allergens first (`UT.saveAllergens`, `app.js`); refused or in conflict = the item stays open, nothing else is saved | `e2e/tests/allergens-save-together-8365.spec.ts` |
| H3 no limit on an old declaration | the main till reports `catalog_in_sync`; losing it is reported in the same tick | `TestCatalogInSyncIsReported` |
| M1 `rename_item`, `update_item_details` kept the declaration | another name or description clears it | `TestAllergenClearedByCloudRenameAndDescription` |
| M2 `{"allergens":[]}` alone was accepted | all three lists are needed | `TestParse*` in `internal/allergens` |
| M4 help | German record and notice, UK notice | - |
| Low: touch size | labels and summary at least 44 px | same browser test |

Not done: a way for cashiers to look allergens up while selling.

Red first: `Parse("{\"allergens\":[]}") = &{Allergens:[] ...}, want not declared`; `rename item: declaration
"{\"allergens\":[],...}", want cleared=true`; `undefined: catalogInSync`. The browser test was written before the fix but
first ran after it. With the fix taken out all four tests fail (Nuts "Expected: checked, Received: unchecked"; label height
"Expected: >= 44, Received: 21.875"); with it all four pass.

Merge order (written when it was 179): every migration below 179 (PR 3120, the card slip branch, PR 3140, online ordering) in the same or an earlier
release.

## Legal decision, 2026-12-24

Wording from ut-docs `legal-reviews/2026-12-24-allergen-declarations-8365.md` (7.5, second read 7.8):

- Editor labels: "No allergen information" and "None of the 14 allergens is an ingredient" (the help's words for the
  answer, 7.5); `allergens.intro` quotes the new menu text. The guest's own sentences live in ut-cloud.
- Help (en): the paragraphs of 7.5 (responsibility, cereals and nuts, the four claims, "May contain", keep it on paper)
  and the new menu texts.

Red first: `panel lacks "None of the 14 allergens is an ingredient"`, `panel lacks "No allergen information"`.

## Second review (Fable), 2026-12-24

Read on e220d3f8f; fixed in new commits.

- H-A, every rename clears: triggers in `179_allergen_declaration.sql` clear a renamed item, variant or option, and the
  options of a renamed modifier group, on every path, unless the same write sets a new value (a person who saw both, a
  replica copying its main till). A save that renames and declares together resolves against the value before the
  save. `TestAllergenKeptByOrdinaryEdits` no longer renames; `TestAllergenClearedByEveryRename` covers SaveItem,
  SaveVariant, SaveGroup (option and group) and plain SQL. Red: `renamed variant still declares
  "{\"allergens\":[],...}"`, `audit rows for the clear = 0, <nil>; want 1`. Migration checksum pin updated.
- M-B, audit: `AllergenRepo.SetAs` and the item save write `allergens_declared` (with the conflict) inside the
  transaction and return its error; every clear writes `allergens_cleared`. The handler no longer drops the audit
  error. `TestAllergenAudit` was written after the code (not red first). The conflict sentence of `cloudSaveItem` is
  pinned as the text ut-cloud reads.
- M-C, merge order: this PR first. ut-cloud's `TestReferenceMirrorsPOS` and `TestTillMirrorListMatchesCatalogue` need
  this branch's reference list. The PR's `cloud-mirror:none` line is wrong and changes when the ut-cloud PR exists
  (the cloud repo is private; no PR is opened from here).
- M-D: `TestCheckinCarriesCatalogInSync` (main sends it, a replica never, no plugin field replaces it) and
  `TestCatalogOutOfSyncIsReportedInTheSameTick` on the extracted `reportAfterDirectives`. Red: `undefined:
  reportAfterDirectives` (build).
- Low: a rename while the switch is off clears too (the triggers do not read the switch); RELEASING.md step 5 names
  `SaveItemAllergensMinTillVersion`.
- Found by the wider test run: a trigger on the group table broke the replay of migration 034 (it rebuilds the options
  table), so `SaveGroup`, the only writer of group names, clears the options of a renamed group; the triggers are
  `IF NOT EXISTS` so a replay restores them. The item page's save script changed the switched-off page
  (`TestItemsRail_SwitchOffIsByteIdenticalToMain`); it is now inside the switch. The allergen routes were not
  classified for demo mode (`TestDemoRouteClassification`). Plain SQL that renames a group does not clear its options.

## Third review, 2026-12-24

- High: `ModifierRepo.UpdateGroup` (the till's modifier form) now clears a renamed group's options with an audit row,
  in one transaction. Red: `renamed option still declares "{\"allergens\":[],...}"` for the new UpdateGroup case.
  Writers of a group name: `SaveGroup`, `UpdateGroup`, the two inserts (new groups), the replica's LAN apply and a
  backup restore (whole rows, values included).
- The item form: a Save that renames a declared item answers `HX-Trigger: allergens-cleared` and the form shows
  `allergens.renamed_cleared` instead of Saved (switched off the page stays main's). Red: `HX-Trigger = "", want
  allergens-cleared`.
- Pinned: the item trigger's keep clause (mutation check: without it the test reads `""`), and the tick's hand-over of
  wasInSync through the extracted `pushMainSnapshot` (red: `undefined: pushMainSnapshot`).
- Merged origin/main `f3ca80688` once; `web/help/img/manifest.json` took main's side and the surface hashes were
  refreshed (`Docs-Shots-Unchanged: true`). Main is at migration 172, so the PR still waits for 173 to 178.
