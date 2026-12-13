# Release notes v0.40.0

Docs-only change: `web/release-notes/en/v0.40.0.md` (English only; translations come from Weblate, ADR-0160).

- Source: `git log --first-parent v0.39.0..origin/main` and the 2026-12-13 shop-details review records.
- Left out on purpose: reference-data packs, shop-type defaults and the Recent changes page (they switch on in the cloud, not claimed), the unsigned-sales list (flag off). No certification claims (ADR-0040).
- Checks run: `scripts/ci/guard-release-notes.sh v0.40.0`, its `_test.sh`, `go test ./internal/releasenotes/`.
- AI-written, owner may reword.
