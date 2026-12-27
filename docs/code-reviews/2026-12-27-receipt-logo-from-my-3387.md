# The receipt logo from Manage shop (ut-docs#3387)

Independent review: `ad619dbce31664caa`, 27 December. Not approved at `b666f859e`; the answers are below, second round approved at
`7c6411226767cfde0adf16271150c76fe1467b8a`.

Answers to the review:

- A logo, place or switch saved at the till while the picture was downloading (up to a minute) was overwritten. Now the
  picture is fetched and checked first. Then, under `receiptLogoMu` (also taken by the designer's upload and remove), the
  logo is compared again, and the two settings once more in their own write (`SetManyIfSame`), because an additional
  till and the assistant write them too. The old picture comes back before the lock is released.
- A picture file over 5 MiB is refused. The file is synced before it replaces the old one.
- An all-white picture is accepted, as in the designer.
- Known: a crash between the picture and its settings leaves the new picture with the old place. The message sent again is
  then refused as changed; the owner sees the real state and saves once more.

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
