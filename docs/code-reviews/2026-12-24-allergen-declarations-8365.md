# Review: allergen declarations on items, variants and options (ut-docs#8365)

- Date: 2026-12-24
- Scope: branch `feat/8365-allergen-declarations`: `internal/allergens`, migration `175_allergen_declaration.sql`,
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

- **Migration number 175** leaves 173 and 174 to PR 3120. Merge after it, or renumber.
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
off by default and in the screenshot run, so no shot changes. The panel itself was not opened in a browser.
