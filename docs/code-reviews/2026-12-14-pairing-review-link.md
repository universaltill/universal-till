# Review: pairing banner / sync dot land on Approve-Deny, waiting card layout, name-in-use window (ut-docs#8240)

Author: Sonnet 5.5 (Dev + orchestrator). Reviewer: Opus 5.5 (independent subagent). Tester: separate Sonnet agent.
Pre-flight: gofmt, build, vet, affected go tests, Playwright specs run; full gate run by the Tester agent (see PR).

## What shipped
- Banner Review link and the sidebar sync-chip dot (when a request is waiting) open Settings > Tills & devices > Add a till, on the "Waiting for you" card.
- The same card sits at the top of Other tills (only when something is waiting; ids suffixed `-o`, `?scope=others`, so ids never duplicate).
- The pending table is now one stacked block per waiting till: no table, no overflow-x. PIN has a visible label; Approve/Deny wrap.
- "Name already in use": live window cut from 24h to 10 minutes (`replaceLiveWindow`); the reason names the till holding the name and when it was last seen (new key `tills.pending.name_in_use_holder`); clearer replace-select label; no useless self-link in Other tills.
- A renamed request from the same device replaces that device's older pending request (any name), so the old name stops blocking.
- Manual topic `web/help/en/multitill.md`, English strings + meta only.

## Findings (Opus reviewer)
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | blocker | `TestCreatePending_FullQueueKeepsRequestersOldRow` assumed a renamed request is a new row | Fixed: test now asserts the replace-at-cap and that a stranger still gets ErrPairQueueFull |
| 2 | blocker | `TestPendingCardOffersCandidatesWithoutDeviceID` asserted old label | Fixed |
| 3 | major (security) | `sameDevice` bypass trusted a self-asserted device id and could take over a LIVE till with one approval | Fixed: bypass removed from the enrol path and the card. A device id never lifts the live check |
| 4 | major | A real reinstall gets a new device id, so only the window fixes the reported bug | Accepted, test rewritten: same id + live = blocked; quiet 11 min + new id = approvable |
| 5 | minor | 10-minute window also governs replace candidates, validateReplaceChoice, rename | Accepted: reviewer agrees for name-in-use; a till offline >10 min is replaceable only by a manager approval of that exact name. Follow-up idea: warn when the old entry holds sales |
| 6 | minor | Broadened DELETE lets a spoofed id wipe another device's pending request | Accepted: nuisance only, no data harm; follow-up `AND role = ?` |
| 7 | minor | Permanent empty card at top of Other tills | Fixed: card renders only when something waits, with heading and help |
| 8 | minor | Others poll (10 s) rebuilds the card; `replace_of` select not in the busy guard | Accepted (pre-existing guard gap); follow-up |
| 9 | minor | disabled Approve not tied to reason; holder name not in bdi | aria-describedby added; bdi in a printf string deferred |
| 10 | minor | unused `tills.pairing.device_label`, stale CSS comment | CSS comment fixed; key left (baseline is shrink-only, other locales hold it; Weblate prunes) |

## Verification
- Go: pages + data suites green; new tests: renamed request, name-in-use live window with holder text, reinstall with new id.
- Playwright `pairing-review-link-8200.spec.ts`: banner Review click shows Approve/Deny; chip dot click shows Approve/Deny; Other tills top card; scrollWidth <= clientWidth and no control outside the card at 1000/1300/1846px, on both cards.
- Own debug till: not used (owner's 18081/28080 untouched); the e2e till on 8091/9091 seeded real pending pairings.

Verdict: approve after the fixes above.
