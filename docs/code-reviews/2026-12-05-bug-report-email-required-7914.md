# Review: contact email required in the till bug-report panel (ut-docs#7914)

- **Change**:
  - `POST /api/issue-reports` (`internal/pages/issue_report_page.go`) refuses a missing, blank or malformed `contact_email` with a localized 400 and `X-UT-Field: contact_email`, after the note check; nothing is saved. `issuereport.SaveReport` stays lenient (no other caller of the route; crash/diagnostic paths call `SaveReport` directly).
  - `bugreport_contact.html`: `required` + `aria-required="true"`, label from the new key `issuereport.contact_email_required_label` ("Email for questions", no "(optional)").
  - `bugreport_panel.html` JS: Send checks note, then field present (else re-requests it), then blank (`contact_email_required`), then format (`contact_email_check`); a blocked Send sends nothing, focuses the field, clears the status line (UX A1). A 400 with the field header shows the server's localized text under the field. A blank draft value no longer overrides the prefill on restore (AC11).
  - i18n: three new English keys with `en.meta.json`; `contact_email_label` / `contact_email_invalid` removed from both files so translated packs cannot say "optional" for a required field (legal L1).
  - Help `web/help/en/bug-reporting.md` step 3; `make docs-shots` (bug-reporting PNGs + manifest); 4 panel-embedding goldens refreshed (diff = panel script lines only).
  - ut-cloud unchanged on purpose: it stays lenient so older tills still send.
  - ut-docs (branch `docs/7914-bugreport-email-required`): `reference/app-data-inventory.md` D25 + store forms, legal record `legal-reviews/2026-12-05-bug-report-email-required-7914.md`.
- **Author**: Sonnet subagent. **Tester**: separate Sonnet subagent (driven run at 1024x600 and 360x740, touch emulated; gate: vet, golangci-lint 0 issues, `go test ./...` green — `internal/plugins` needed `-timeout 25m` locally under load, no diff there —, ~113 CI guards, both e2e suites). **Reviewer**: Opus 5.5, one round; verdict approve after fixes.
- **Pre-flight**:
  - help topic → updated (step 3).
  - `make docs-shots` → run, committed; `guard-docs-shots.sh` passes. The M1 fix afterwards is JS-only with no pixel effect: surface record refreshed with `update-docs-shots-surface-hash.sh` (trailer `Docs-Shots-Unchanged: true`).
  - en.json / en.meta.json → 3 keys added, 2 removed, English only (ADR-0160); `guard-i18n.sh` and `guard-i18n-meta.sh` pass.
  - `reference/` → ut-docs D25 and store forms updated; legal record added (Legal phase, Sonnet).
  - README → n/a. RTL → no new CSS; input keeps `dir="ltr"`.

## Findings

| # | Severity | Finding | Resolution |
|---|---|---|---|
| I1 | important | ut-docs D25 still said the operator "can change or clear it" | Fixed: "can change it (a blank or malformed address is refused)" |
| I2 | important | Legal record assumed the label visibly "says required"; shipped label is "Email for questions" | Fixed by amending the record to what ships (aria-required, blocking message at Send, help step 3) and re-assessing Art. 13(2)(e): stays Low. F1/F2 flipped to BUILT |
| I3 | important | AC11 e2e (`bugreport-draft-7831.spec.ts`) passed without the fix: e2e tills have no shop email, so prefill and old behaviour were both `''` | Fixed: the test seeds `shop.details.email` via `POST /api/settings/shop-details` and asserts the prefill. TDD re-verified: with the `trim() !== ''` condition reverted the test fails (`Expected "shop@example.com", Received ""`); restored, 5/5 pass |
| M1 | minor | A Send that found no field left "Enter an email address…" in the status line after the field arrived | Fixed: `htmx:afterSwap` clears that stale line. Remaining part (a GET that keeps failing has no own message) → follow-up card |
| M2 | minor | Browser `type=email` is stricter than `shopdetails.Normalize` (e.g. non-ASCII local part): such a stored shop email must be retyped | Accepted for now (operator can type another address) → follow-up card |
| M3 | minor | No e2e for the server-message path (400 + `X-UT-Field` text under the field) | Go tests cover the server side → follow-up card |
| M4 | minor | A page left open across a till upgrade shows the old "…or leave it empty" text once | Accepted (architect risk 2): one full page load fixes it |
| M5 | minor | Help step 3 should say the prefill applies "if one is set" | Follow-up card (needs a docs-shots run) |
| M6 | minor | docs-shots not yet regenerated at review time | Done |
| N1-N4 | nit | comment wrap/length in `bundle.go`; hint meta could cite the 7914 record; `aria-required` redundant | Left as is |

After the fixes: `bugreport-draft-7831`, `bugreport-panel`, `bugreport-panel-persists-2342` e2e green (34 tests); golden tests green; `guard-docs-shots`, `guard-i18n`, `guard-no-native-confirm`, `guard-mail-addresses`, `guard-fixed-dates`, `guard-rtl-logical-css` pass; ut-docs `guard-store-listings.sh` passes.
