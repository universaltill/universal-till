# Hardware TSE (cryptovision) on Linux and Raspberry Pi: mount example

**UNVERIFIED.** No real card has been used with these files. The option set
is derived from how the vendor's library opens the card (research note,
section 2), not from a vendor statement. It stays unverified until hardware
gate H9 (owner test sheet, section D) is filled in.

## What the card is

A mass-storage volume (FAT or exFAT) with one 8192-byte file, `TSE-IO.bin`,
at its root. The till reads and writes that file with `O_DIRECT`, so:

- the volume must be mounted by the OS first (the till never mounts it, needs
  no root, no udev rule and no D-Bus),
- the till user needs read and write on the mount,
- the file system must be vfat, exfat or msdos (anything else is ignored),
- no network file systems. Do not format the card.

## Desktop Linux

A desktop automounts the card at `/media/<user>/<LABEL>` for the logged-in
user. The till finds it by itself (it reads `/proc/self/mountinfo`). If the till
runs as a different user than the one logged in, use the headless setup below.

## Headless (Raspberry Pi, kiosk, service user)

1. Plug the card in (USB reader; the Pi's own SD slot is unverified).
2. `lsblk -f` and note the card's UUID and type. `id <till user>` for uid/gid.
3. Copy `mnt-tse.mount` and `mnt-tse.automount` to `/etc/systemd/system/`,
   edit `What=`, `Type=`, `uid=` and `gid=`.
4. `sudo mkdir -p /mnt/tse && sudo systemctl daemon-reload &&
   sudo systemctl enable --now mnt-tse.automount`
5. `ls -l /mnt/tse` must show `TSE-IO.bin` (8192 bytes), owned by the till user.
6. In the till set the card path (setting `fiscal.signing_device.path`) to
   `/mnt/tse`. A set path wins and skips discovery.
7. Stop a desktop automounter (udisks2) from also mounting the card, or it
   will be mounted twice.

Using another mount point means another unit file name: `/media/tse` is
`media-tse.mount`. Check with `systemd-escape -p --suffix=mount /media/tse`.

## Rules the till enforces

- One process at a time: the till takes an exclusive `flock` on `TSE-IO.bin`.
  A second process (or a second till) gets "card in use". Do not read the card
  from any other program (`cat`, `dd`, a backup job) while the till is selling.
- Two cards connected and none chosen: the till asks, it never guesses.
- Card pulled: signing fails closed (disconnected) until it is back.

## To confirm on the first real card (H9)

Whether `O_DIRECT` works on the chosen reader and on the Pi's own SD slot,
whether `flock` works on vfat/exfat, the errno of a pulled card, and whether
`uid=,gid=,umask=0077` is enough. Record `findmnt -no OPTIONS /mnt/tse` and the
reader model in the owner test sheet. The vendor named the Kingston MobileLite
Plus reader and tested Ubuntu 18.04 and Debian 11; document only what was tested.
