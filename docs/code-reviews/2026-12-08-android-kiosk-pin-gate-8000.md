# Android kiosk pin gate (ut-docs#8000)

A fresh Android tablet could be screen-pinned on any `/self-order` page with
no way out: the shell asked Android to pin on every self-order load and
every resume, whether or not setup was finished or anyone had a manager PIN,
and nothing told staff how to leave.

## Change
- Go: `internal/pages/kiosk_pin_ready.go` (`kioskPinReadyFrom`, live
  `kioskPinReadyNow`): ready only when `setup.completed` is true and an
  active manager/admin/super_admin has a PIN; any read error means not ready.
  Exposed as `kiosk.PinReadyProvider` and `mobile.KioskPinReady()`. No new
  SQL (reuses `ListActiveUsersWithPIN`, `auth.User.IsManager`).
- Android: `KioskPinLogic` (pure JVM) and `MainActivity` wiring: readiness
  gate, one pin request per kiosk entry, resume re-asserts only a confirmed
  pin, tappable red banner asks again, a hand-off toast on the first
  confirmed pin of each entry, and a 3 s hold in the physical top-right
  corner opens the PIN-gated `/login?next=kiosk`. Two English strings with
  meta.
- Docs: `android/README.md` kiosk section and device checklist,
  `web/help/en/self-order.md`, docs-shots hashes refreshed.

## Review (independent, different model from the author)
Phases: BA, Architect, UX (gate passed with conditions, applied), Dev,
Tester (mutation testing: 8/9 Go mutants and 9/9 Kotlin mutants caught; the
missed one, dropping the `pages.Init` wiring, now has
`TestInit_RegistersKioskPinReadyProvider`), Reviewer.

Tester findings, fixed before review: two leftover `}` lines in
`MainActivity.kt` (would have failed the Gradle build); stale docs-shots
record.

Reviewer findings:
- **M1 (medium) — fixed.** `KioskPinLogic.onPageFinished` checked `!ready`
  before "already requested this entry", so one failed readiness read (DB
  error, timeout) on the 60 s idle-reset reload unpinned a live kiosk and the
  next load showed the pin dialog to a customer. The requested-this-entry
  check now comes first. Test `failedReadinessReadKeepsARequestedPin`, seen
  failing without the fix (13 run, 1 failure) and passing with it (13/13).
- **L1 (low) — fixed.** The 96 dp escape corner overlaps the banner, so
  lifting the finger after the 3 s hold also counted as a banner tap and
  re-asked for the pin. Once the hold fires, the rest of that gesture is
  cancelled for the views below (`dispatchTouchEvent`).
- **L2 (low) — accepted.** Banner tap does nothing when the readiness read
  fails; the till is then deliberately unpinned, and the banner text still
  says how to leave.
- **L3 (low) — accepted.** The readiness read runs on the UI thread per
  self-order load; it is two local SQLite reads (WAL), bounded by the
  existing busy timeout.
- **L4 (low) — accepted, owner decision D2 on the card.** The toast and
  banner name the hold route; it still needs a staff PIN.

## Decisions to confirm on the card
- D1: no PIN-setup door from the kiosk; the hold opens the existing
  PIN-gated sign-in (a customer must not be able to mint a manager PIN).
- D2: exit instructions appear in the native toast and the red banner only,
  never on the customer page.

## Verification
- gofmt, `go build ./...`, `go vet`, golangci-lint 0 issues; `go test` for
  `internal/kiosk`, `mobile` and `internal/pages` (pages run alone: pass).
- Kotlin logic + tests compiled with the embedded Kotlin 2.0.21 compiler
  and run under JUnit 4: 13/13.
- Build-job guards run locally (i18n, i18n-meta, android-i18n, help-topics,
  help-breadcrumbs, help-terms, no-showmodal, rtl, compliance, competitor,
  mail, data-access, deadcode-growth, docs-shots).
- Not verified here: no Android SDK or device in this lane, so
  `MainActivity.kt` compiles first in `android-ci`; Toast fit, banner
  height, real touch and screenshots are the owner device step in
  `android/README.md`.

Pre-flight: help topic → updated (`web/help/en/self-order.md`); docs-shots → refreshed by `make docs-shots` (no PNG shows the native banner/toast); Android strings → updated with `android/i18n/strings.meta.json`; `en.json` → n/a (no web key); README → updated (`android/README.md`); reference/ADR → n/a (narrows when the existing pin engages; no ADR contradicted); mirrors → n/a (no cloud-mirror file); follow-ups → readiness on check-in, Settings hint when no manager PIN exists, accessible alternative to the hold, native unlock #1513 — epic ut-docs#7175 checklist lines.

Verdict: approve.
