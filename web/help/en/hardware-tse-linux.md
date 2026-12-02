---
id: hardware-tse-linux
title: Hardware TSE on Linux and Raspberry Pi
section: Setting up your shop
order: 115
public: false
summary: "Use a cryptovision TSE card (SD or USB) on a Linux or Raspberry Pi till: how the card must be mounted, how to point the till at it, and what the messages mean."
keywords: [tse, hardware tse, cryptovision, fiscal, germany, sd card, usb, linux, raspberry pi, mount, fstab, systemd, headless]
---

# Hardware TSE on Linux and Raspberry Pi

The fiscal signing card (TSE) is an SD or USB card that holds one file, `TSE-IO.bin`. The till signs every sale through it. On Linux the system has to mount the card first; Universal Till then finds it by itself, or you tell it where it is.

This has not yet been tried with a real card on every kind of reader. Treat the mount options below as a starting point.

## On a desktop

1. Plug the card in. Do not format it and do not put other files on it.
2. The desktop mounts it (usually under `/media/<your user>/`). The till recognises it by its file system ID, so it still finds the card after it is plugged back in.
3. If you have more than one TSE card connected, the till asks you to choose one and never guesses.

## On a Raspberry Pi or a till without a desktop

Nothing mounts the card for you, so set up a fixed mount point:

1. Plug in the card (a USB card reader is the safe choice).
2. Run `lsblk -f` and note the card's UUID and type (`vfat` or `exfat`).
3. Mount it at a fixed place such as `/mnt/tse`, owned by the user the till runs as, with the options `uid=`, `gid=`, `umask=0077` and `noatime`. Ready-made example units are in `packaging/linux/tse/` in the till's source.
4. Check that `ls -l /mnt/tse` shows `TSE-IO.bin`, 8192 bytes.
5. In the till, set the card path to `/mnt/tse`. A path you set is used as it is and the till does not search.

The till needs no administrator rights and no extra driver.

## Keep the card to yourself

The card maker requires that nothing else reads or writes the card while the till is selling. The till locks the card file, so a second program or a second till is refused. Do not copy files from the card, do not run backup or sync jobs on it, and do not let another program mount it as well.

## What the messages mean

- **No card found:** the card is not plugged in or not mounted. Run `lsblk -f` and `mount`, then check the path you set.
- **Card in use by another program:** another process holds the card file. Close it, then try again.
- **Card disconnected:** the card was removed or lost power while selling. Sales that need a signature stop until it is back (fail closed). Plug it in again.
- **More than one card:** choose the right card from the list.

The card must use FAT or exFAT. Other file systems are ignored.
