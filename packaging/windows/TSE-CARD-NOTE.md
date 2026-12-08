# Hardware TSE card on Windows: installer note

Applies only to a shop that uses the cryptovision hardware TSE (SD or USB
card). Nothing here is needed otherwise. Source of truth for the design:
ADR-0229 and the cryptovision TSE design (#7352).

## What the installer does and does not do

- The till runs as the normal signed-in user. No service, no driver and no
  administrator step is added for the card. The installer never changes
  Windows Defender, indexing or backup settings: we document, the shop (or
  its IT person) decides.
- The till opens `TSE-IO.bin` on the card exclusively (share mode 0), with
  unbuffered write-through I/O. The card vendor requires that no other
  process touches the card while the till is using it.

## Text for the installer page and the shop's IT person

> Keep the TSE card to yourself. The fiscal card must not be scanned,
> indexed or backed up by anything other than Universal Till. Please
> exclude the card's drive letter from:
>
> 1. Antivirus real-time and scheduled scans (in Windows Security:
>    Virus & threat protection > Manage settings > Exclusions > add the
>    drive). Do this only for the card, not for other drives.
> 2. Windows Search indexing (Indexing Options > Modify, untick the card).
> 3. File History, backup and sync tools (OneDrive, Veeam, Acronis and
>    similar): do not include the card.
>
> Do not open the card in File Explorer while the till is selling, and do
> not format it. If the till says the card is "in use by another program",
> close the program that holds it (often a backup or antivirus scan).
> Removing the card while selling stops signing; re-insert it, the drive
> letter may change and the till finds the card again by its volume serial.

## Why

A parallel read or write of `TSE-IO.bin` (antivirus scan, search indexer,
backup) makes the exclusive open fail (`ERROR_SHARING_VIOLATION`, shown as
"card in use") or, worse, disturbs an exchange in progress. The exclusions
are a recommendation: Universal Till cannot and does not change them.

## Unverified (real card needed, owner test sheet section G)

Whether the plain path `E:\TSE-IO.bin` behaves like the vendor's
`\\.\E:` form; which readers report DRIVE_REMOVABLE versus DRIVE_FIXED;
whether a normal user can open the volume file unbuffered on every reader.
