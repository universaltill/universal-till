# Review: ut-docs#6399 account deletion page (email route) + About link

- **Date:** 2026-12-14. **Reviewer:** independent Reviewer agent (Fable 5.2), not the Dev. Read-only: nothing committed, pushed or edited.
- **Scope:**
  - `universal-till` worktree `universal-till/temp/6399-final/ut`, branch `feat/6399-about-delete-link`: `internal/pages/about_page.go`, `internal/pages/about_6402_test.go`, `web/help/en/about.md`.
  - `ut-website` worktree `temp/6399-final/web`, branch `feat/6399-deletion-page`: new `src/content/legal/en-gb/account-deletion.mdx`, `tests/legal-pages.spec.js`.
- **Pre-flight:** help topic updated in the same branch (yes); no new i18n keys (existing `about.delete_account_*` reused); no secrets; no shop or client names; no new file writes or cwd-relative paths; no ADR contradicted by the code, but see H1 for ADR-0194 section 8.

## What shipped

The About constant `aboutDeleteAccountURL` goes from empty to `https://universaltill.com/en-gb/app/legal/account-deletion/`, so the "Delete your account" row now renders on every channel (link, or address text on a unix kiosk). The website gains a legal page that tells the account owner to email support@universaltill.com from the account address, with a retention table. The page makes no claim of a self-service flow.

## Verification I ran

| Check | Result |
|---|---|
| `go test ./internal/pages -run About -count=1` | ok |
| `go vet ./internal/pages` | clean |
| `npx playwright test tests/legal-pages.spec.js` | 31 passed, both new tests included |
| Website guards: compliance-claims, mail-addresses, competitor-naming, plan-names, claude-claims, documented-paths | all exit 0 |
| `dist/en-gb/app/legal/account-deletion/index.html` and `dist/en-gb/legal/account-deletion/index.html` | both exist; the twin is generated for every locale by `src/pages/[...lang]/app/legal/[slug].astro` from the legal collection, so the constant's path is real |
| Sitemap | one `account-deletion` entry (en-gb only, fallbacks left out as designed) |
| Retention figures vs `privacy.mdx` | 30 days after shop deletion, invoices 6 years after the financial year end, backups within 90 days, fiscal reports for their legal period: all match |
| Company number 11442274, "Information Commission", support@ address | match `privacy.mdx` and `app-privacy.mdx` |
| Shop deletion with a 30-day window exists in my. (`ut-my-shop/src/deletedShop.ts`) | yes, so "the same 30-day window as deleting a shop yourself" is supported |

Not done by me: a revert-run-restore of the constant. The worktree was being mutated by another agent while I read it (the constant was `""` between 20:03:53 and 20:04:13, with a `go test -run About` in flight), which looks like the Tester doing exactly that check. I did not touch the tree. By reading: with the constant empty, `TestAboutDeleteAccountURL_RealPageNoPurchasePath` fails on its `Fatalf`, so the pair of tests is not a false pass. The live site was not checked; the page is not deployed yet.

## Findings

### High

**H1. The page does not meet ADR-0194 section 8 or the card's acceptance criteria; it is an interim, and the card must stay open.**
ADR-0194 (Accepted 2026-11-17, binding) says: "A self-service Universal Till ID deletion page exists before the first Play or Apple submission." The card's AC is "a throwaway account is deleted end to end". This change delivers an email request route. Apple's guidance for 5.1.1(v) says an app outside a highly regulated industry should not require an email or support flow to complete deletion, so App Review may reject the email route. Shipping this as a stop-gap is reasonable (a real page beats a hidden row), but:
- the PRs must say "part of #6399", never a closing verb;
- nobody should record 5.1.1(v) or ADR-0194 section 8 as satisfied on the strength of this page;
- whether to submit to Apple with the email route, or wait for the my. flow (ADR-0231, Proposed), is an owner decision.
Status: open, not fixable in this diff.

### Medium

**M1. The in-app purchase case is missing.** The page says "If you pay for a plan, it ends at the end of the period you have already paid for. We take no further payment after that." ADR-0197 (Accepted) makes Apple or Google in-app purchase a second billing source. For a plan bought through a store, we cannot stop the billing; the user must cancel in the store, and Apple expects the page to say so. If no in-app subscription is on sale yet the sentence is true today, but it becomes false the day one is. Suggested line: "If you bought the plan through the App Store or Google Play, cancel it there; we cannot cancel it for you."

**M2. "Deleted or made anonymous ... when the request is carried out" for billing-contact details contradicts the next row.** Invoices are kept 6 years and carry the business name, billing address and VAT number. Say so: the details are deleted from the account records but stay on the invoices that are kept.

**M3. The retention table is not complete against `privacy.mdx`.** It leaves out data the privacy page says we hold with their own periods: the shop audit trail (365 days), service logs (14 days), billing events (35 days), till connection-address history (90 days), and support emails, which include the deletion request itself. The page ends with "what we erase and what we must keep", so a reader takes the table as the full list. Add a row or one sentence pointing at the privacy page for the short-lived logs, and say the request email is kept as a support record.

**M4. Shops are switched off at once, but the paid plan runs to the end of the period with no refund.** For a yearly plan that can mean months paid for a shop that is already off and then erased after 30 days. The text is consistent with `refunds.mdx` ("we don't refund part of a period"), but the page should say it plainly before the user sends the email, or the order should be: plan ends, then the shop is switched off. This is a product and legal call; it needs a `Skill(legal)` pass, which I did not find for this text (see M5).

**M5. No legal review record for the new page.** The website README treats legal copy as changed only with a legal pass, and the earlier legal records name #6399 as needing owner-confirmed retention figures. The figures reuse published ones, which is good, but the new statements (one-month answer, identity check, member removal, no refund, order of switch-off) are new legal text. Run the Legal role and get the owner's publish OK before merge.

### Low

- **L1.** Acceptance record row: the page says "6 years after the contract ends"; `privacy.mdx` says "at least 6 years ... and delete it when it is no longer needed". Use the same words.
- **L2.** Code comment `// Self-service-free Universal Till ID deletion page` is unclear English. Write "Universal Till ID deletion page (email request route; the self-service flow is not built yet, #6399)".
- **L3.** `if !strings.Contains(body, aboutDeleteAccountURL)` is vacuous on its own when the constant is empty; it is only safe because the second test pins the constant. The test also does not assert link versus text per channel (`data-testid="about-delete-account-link"` or `about-addresses`), as it does for privacy. Add that assertion.
- **L4.** Help topic and page say "export it under Settings, Data management". That screen offers backup and restore, plus exports only through an installed export plugin. "Back up" is the accurate verb.
- **L5.** Help step 4 says "Tap Delete your account to open the page"; on a kiosk the address is shown as text. Step 2 already explains this for the other links; extend it to this one.
- **L6.** `app-privacy.mdx` "Your rights" says "use the account deletion page linked in the app" with no link, and `privacy.mdx` does not mention the page. Link both to `/en-gb/legal/account-deletion/`.
- **L7.** The website test's denylist ("certified", "iso 27001", "soc 2") is fine but weak as proof of "no unproven claims"; the real guard is `guard-compliance-claims.sh`, which passes. No test asserts the page does NOT promise a self-service button; a line such as `not.toContainText("Delete account" button wording)` is optional.
- **L8.** The page says "We never delete an account on a request from an address that is not the account's own", then offers a route for people who lost the address. Not a contradiction if identity is proven another way, but say "without other proof that it is you".

### Checked and fine

- No self-service claim anywhere in the page, help topic or strings (`about.delete_account_help`: "is done on the Universal Till website" is acceptable).
- UK GDPR citations: Article 17 (erasure), Articles 15 and 20 (copy, portability), one-month answer (Article 12(3)) are correct. Regulator named as in the other pages.
- No certification or security claims. No plan prices, no competitor names.
- In-app twin: chrome-less, noindex, canonical to the normal page, no Pricing or sign-up link; the refund link is rewritten to `/app/legal/` by `app-legal-links.js`.
- Paid shops in the cloud (export on request, erasable) and local shops on the till: matches the standing rule.
- English-only strings; other locales serve the English text labelled as fallback.

## Verdict

**Changes requested before merge; code is sound.** The Go change, the URL and both test sets are correct and pass. Blocking before merge: M1, M2, M3 (text fixes, small) and M5 (legal pass plus owner publish OK), with M4 decided in that pass. H1 does not block this interim merge but blocks closing #6399 and any claim that Apple 5.1.1(v) or ADR-0194 section 8 is met; it needs the owner's decision on submitting to Apple with an email route.

Merge order when ready: website first and deployed (confirm the live twin returns 200), then the till change, or the About link points at a 404.

## Deferred

- Self-service flow in ut-cloud and ut-my-shop (ADR-0231, Proposed): stays on #6399.
- Final copy of this record into each repo's `docs/code-reviews/` before the PR opens (the orchestrator commits; this file is the source).

## Resolution (Dev, 2026-12-14)

Tester defects 1-3 and review M1-M4 fixed: help-text key reworded, the Go test now also asserts the link or address row, page states the store-subscription case, the paid-period/switch-off consequence, the contact-detail row, and the extra retention periods; the code comment no longer says "self-service". H1: this is the interim email route, part of #6399, not the self-service flow; the PRs say so and the owner decides whether to submit to Apple with it. M5: a Skill(legal) pass and the owner's publish OK are still owed on the page text. Merge order: website first and deployed, then the till change.
