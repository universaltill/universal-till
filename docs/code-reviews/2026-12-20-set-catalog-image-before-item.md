# set_catalog_image that arrives before its item (images-1220)

Owner complaint 2026-12-20: images imported from Shopify never reach the till.

## Finding

`cloudsync.tick` applies the check-in's directives (`handleGenericDirective`,
cloudsync.go "for _, d := range dirs") and only afterwards pulls the catalogue
(`pullCloudCatalog`). A gallery imported from a sales channel is queued by the
cloud (`ReconcileGalleryDirectives`, end of every channel pull) in the same
moment as its item. So the first tick that carries the directive does not have
the item yet: `cloudSetCatalogImage` answered "item X is not on this till", which
`apply` turned into a final `failed` result. The cloud records
`CatalogItem.till_gallery_version` when it queues and never queues again for a
failed result, so the item stayed without pictures until someone saved its
gallery in my.

## Change

- `cloudsync.NotOnTillYet` / `ErrNotOnTillYet` (catalog_image_not_yet.go): a hook
  names "the row is not here yet". `apply` leaves such a set_catalog_image pending
  (`statusRetry`: nothing stored, nothing posted) for `notYetGrace` (24 h, first
  seen per directive id, in memory), then fails it for good, so a row that never
  comes (deleted meanwhile) cannot sit in the cloud's pending ceiling (100).
- `cloudSetCatalogImage` (item / category not found) and the two "variant is not
  on item" answers of `cloudSetItemGallery` return it. An unsafe id (could escape
  the asset directory) stays a final error. Error texts are unchanged.

## Tests (written first, failed first)

`internal/cloudsync/catalog_image_not_yet_1220_test.go` (retry, grace, other
errors final, arrival clears the mark); `TestCloudSetCatalogImage_RefusalsWriteNothing`
now also asserts which refusals wait.

## Mirror

`internal/cloudsync/cloudsync.go` is in `scripts/ci/cloud-mirror-files.txt` (id
`stock-receipt`). The change is in the set_catalog_image case only; no stock
receipt line is touched: `cloud-mirror:none not the stock-receipt lines`.

## Not verified

No real till + cloud run; `golangci-lint` not run (another instance held the
lock); `TestChannelOrderVendoredSchemaIsCurrent` fails here only because the
sibling ut-docs checkout is on another branch (unrelated, fails without this change).
