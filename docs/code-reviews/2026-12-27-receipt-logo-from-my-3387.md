# The receipt logo from Manage shop (ut-docs#3387)

Independent review: pending.

- `set_receipt_logo` is carried out on the main till: the picture, its place and whether it prints, together. If a later
  step fails, the earlier ones are undone.
- The message must name the logo as the person saw it. Another one on the till: nothing changes, reason
  `receipt_logo.error.changed`. The wanted state already there: done, nothing written.
- The picture is fetched by checksum with the till's own credential. It must be a PNG with a longest edge of at most 1024,
  and its bytes must match the checksum. The file is written beside the old one and renamed over it.
- The till reports checksum, place and visibility of its logo.
- `applyShopSetup` lost the reason key of every refusal, so my. could only show an English sentence. Fixed, with a test.
  The same line is on `feat/2646-my-parity`.

Known limit: additional tills receive the logo's settings, but not its file (`internal/pages/sync_assets.go` shares item
and category pictures only). Not changed here.

Personal data: none beyond the picture the shop chose. The audit row holds checksums, not the picture.
