# Code review: reader, sync, order numbers, key pull, recovery (2026-12-13)

Status: STUB. The local gate (2026-12-13) is green; the orchestrator's
Reviewer completes the findings below. Branch `fix/reader-pay-button-label`.

## What shipped (17 commits on origin/main)

- Reader app: Built-in reader pay sublabel, item photo upload gating and camera
  message, no on-device background removal on the reader, survive a dead WebView
  renderer (MainActivity `onRenderProcessGone` + `restartApp`).
- Sync: item thumbnails mirror to replicas; photos taken on an additional till go
  to the main till (migrations 158 and 159, `/api/sync/item-photo`).
- Orders (ADR-0259): one shared order-number sequence issued by the main till,
  letter numbers offline (migration 160, `/api/sync/order-no`).
- Journal and customers: customer on every sale, filter by customer, purchases
  link; receipt designer "Print the customer" block; country dropdown falls back
  to the built-in list; category photos shrink to 1024px.
- Key pull (ADR-0258, #8179-#8181): the till pulls and uploads a paid shop's
  Stripe and SumUp keys (`internal/keypull`, `internal/pages/key_pull.go`).
- Recovery (ADR-0257, #8151-#8153): migrate on a copy, verify, swap in, repair by
  re-import; calm recovery page, no Retry button, no "delete the data" advice.
- Pinned by ut-cloud (generated, not hand-edited): `docs/till-settings-registry.json`,
  `docs/shop-type-defaults-matrix.json`, `docs/shop-template-classes.json`.

## Gate fixes made on the branch

gofmt (4 files); fixed-date fixtures; reviewed `core-neutral:allow` markers in
`keypull.go`; `cloud.provider_key_upload_optin` classified shop-wide;
`StatusNoTillKey` exempted from the settings-key scan; three goroutines now
`defer logging.RecoverAndLog`; tests updated (mobile boot-failure test now uses a
newer-app ledger because drift self-repairs; reader sync-route guard registers
item-photo and order-no; address form expects the built-in country list;
items-demotion goldens regenerated for the photo-upload button; cutout e2e spec
expects the disabled Upload Image button); docs-shots manifest regenerated in
`ds-gen` (all PNGs byte-identical) plus a surface-hash refresh.

## Findings

(Reviewer to complete.)
