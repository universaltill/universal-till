---
id: hardware-tse-mac
title: Hardware TSE on a Mac
section: Connecting & extending
order: 239
public: false
summary: Use a cryptovision TSE card with a Mac till — plug it in, allow access to removable volumes once, and keep other programs away from the card.
keywords: [TSE, cryptovision, SD card, Mac, macOS, removable volumes, fiscal, Germany, signing]
---

# Hardware TSE on a Mac

A cryptovision TSE (the fiscal signing card used in Germany) appears on a Mac as an ordinary removable disk. The till reads and writes one file on it, `TSE-IO.bin`, to sign each sale. This page covers what is different on a Mac.

## How to use it

1. Plug the card into the Mac, in an SD slot or a USB card reader. Do not format it and do not let the Mac offer to erase it, even if it says the disk is unreadable.
2. Wait for the disk to appear on the desktop or in Finder. It is mounted under `/Volumes`.
3. The first time the till opens the card, macOS asks whether Universal Till may access removable volumes. Choose **Allow**.
4. If you chose **Don't Allow** by mistake, open **System Settings → Privacy & Security → Files & Folders** (or **Full Disk Access**), switch Universal Till on, then use **Check again** on the till's fiscal device status.

## Good to know

- Keep the card in the Mac while the till is running. **Do not eject it from Finder** during trading; the till shows a clear message and stops signing sales until the card is back.
- Only one program may use the card at a time. If the status says the card is in use, close any other program that has it open, including a second till or a test tool.
- Do not run backup, cleaning or antivirus tools on the card, and do not copy files to or from it.
- Mac support for this card is new: the maker tested macOS up to Big Sur, and it has not yet been confirmed on a real card with the current macOS.
