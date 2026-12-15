# Review: receipt printer step-by-step guide (ut-docs#8108, slice 3)

- Date: 2026-12-11
- Scope: `web/help/en/printing.md` — new section "Connect a receipt printer, step by step" (network, USB, office printer). Docs only, one file.
- Author: routine `:41` (`lane:cloud-41`), Opus orchestrator, one-file docs fix written inline [no-subagent: single help-topic section].
- Reviewer: independent Sonnet subagent (different model from the author).
- Pre-flight: guard-help-topics, guard-help-drift, guard-help-breadcrumbs, guard-help-terms, guard-compliance-claims, guard-competitor-naming, guard-mail-addresses, guard-docs-shots, guard-fixed-dates, guard-private-repo-links — all pass; `go test ./internal/manual/` passes. No docs-shots manifest entry exists for this topic, so nothing to re-pin.

## Verified against code
- Every UI label matches `web/locales/en.json` (`settings.printer.*`).
- Find printers / Print test receipt are manager-only (`{{ if .isManager }}` in `web/ui/pages/settings.html`); "Use for receipt printer" fills the address only, so Save is a separate step.
- Test print uses the saved config (`/api/print/test` → `printerConfig`), so Save-then-Test is the right order.
- `:9100` is appended when no port is given (`internal/print/transport.go`).
- Empty address in system mode = default printer; shelf labels refused on a Regular printer (`catalog.labels.system_unsupported`).

## Findings (all fixed)
1. Minor — unsourced hardware claim ("many printers print a settings slip"): removed.
2. Minor — discovered printer shows Use for receipt / Use for kitchen: step now names the right one.
3. Minor — `/dev/usb/lp0` is Linux-only: added "not Linux/Pi → Network or Regular printer".
4. Minor — no-OS-printer warning in Regular mode not mentioned: added.
5. Nit — "manager or owner" → "manager or admin", plus the cashier PIN prompt on save.
6. Nit — said why Save comes before the test.

Verdict: approve after fixes.
