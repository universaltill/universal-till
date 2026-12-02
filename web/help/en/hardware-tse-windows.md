---
id: hardware-tse-windows
title: Hardware TSE on Windows
section: Setting up your shop
order: 114
public: false
summary: "Use a cryptovision TSE card (SD or USB) on a Windows till: what to plug in, what to switch off so nothing else touches the card, and what the messages mean."
keywords: [tse, hardware tse, cryptovision, fiscal, germany, sd card, usb, windows, antivirus, indexing, backup, drive letter]
---

# Hardware TSE on Windows

The fiscal signing card (TSE) is an SD or USB card that holds one file, `TSE-IO.bin`. The till signs every sale through it. On Windows the card shows up as a normal drive; Universal Till finds it by itself.

## How to use it

1. Plug the card in (reader, or an SD slot). Do not format it and do not put other files on it.
2. Wait for Windows to show the drive. The drive letter does not matter: the till recognises the card by its volume serial number, so if the letter changes after you plug it back in, the till still finds it.
3. If you have more than one TSE card connected, the till asks you to choose one and never guesses.
4. Keep the card to yourself. The card maker requires that no other program reads or writes it while the till is selling. Ask whoever looks after your computer to exclude the card's drive from:
   - antivirus scanning (Windows Security: Virus & threat protection, Manage settings, Exclusions),
   - Windows Search indexing (Indexing Options),
   - backup and sync programs (File History, OneDrive and similar).
   Universal Till does not change any of these settings for you.
5. Do not open the card in File Explorer while selling.

The till runs as the normal signed-in user. It needs no administrator rights and installs no driver for the card.

## What the messages mean

- **No card found:** the card is not plugged in, or Windows has not made it a drive yet. Plug it in again, wait a few seconds.
- **Card in use by another program:** something else holds the card, often a virus scan or a backup. Close it or exclude the card's drive (step 4), then try again.
- **Card disconnected:** the card was removed or lost power while selling. Sales that need a signature stop until it is back (fail closed). Plug it in again; the drive letter may be different.
- **More than one card:** choose the right card from the list.

Some card readers show up to Windows as a fixed disk instead of a removable one. The till still accepts them when the disk uses the FAT or exFAT format and is not your Windows drive.
