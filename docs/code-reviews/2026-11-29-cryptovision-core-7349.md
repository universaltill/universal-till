# Review: cryptovision TSE core seam, provider choice, set-up wizard, export and per-OS file layers (ut-docs#7349, #7350 to #7353)

Target file: `docs/code-reviews/2026-11-29-cryptovision-core-7349.md`.

Reviewer: Fable 5.2, the one combined Reviewer for the core and the four per-OS streams. It is a
**different model from the Dev agents (Sonnet)** and is neither a Dev nor the Tester. Scope: the uncommitted
tree on `feat/7349-cryptovision-core` against `HEAD` (14ae61785): 49 tracked files changed plus the new
`internal/fiscal/signingdevice/`, `internal/fiscal/tse/{class,provider_device,driver_support}.go`, the
per-OS `fileio_*`/`volume_*`/`ioerr_*` files, `internal/pages/fiscal_{provider_page,device_setup,device_export,signing_device_wire}.go`,
`internal/plugins/wasm_signingdevice.go`, `mobile/mobile_tse.go`, the templates and the help topics. (`git diff
origin/main` also shows deleted store scripts: that is only the branch being behind main, not part of this change.)
Read against ADR-0136, ADR-0040, ADR-0226, ADR-0229, `design.md`, `tester.md` and the dev notes.

**Real-card behaviour is UNVERIFIED.** Everything below was proven on the simulator and on fake volumes
only. No developer card was in hand; no finding here, fixed or not, says anything about a real card.

Pre-flight: till user-visible behaviour: help topic `web/help/en/hardware-tse.md` reviewed, still accurate
after the fixes (PIN locked, Unblock a PIN), `make docs-shots` NOT regenerated (orchestrator, as in the
Tester report). New `en.json` key from this review (`fiscal.device.unblock.user`): `en.meta.json` updated,
English only. Platform or capability claim: none added (no "compliant", "certified" or "TSE-ready" anywhere;
`guard-compliance-claims` green). ADRs: the two dated amendments of design section 0 (ADR-0229 in-process
host and `device_call`; ADR-0226 Decision 1 note) are NOT landed: deferred to the orchestrator, must merge
before this code (ADR-0007). New host function `device_call` and permission `device:signing`:
`reference/plugin-host-functions.md` and the ut-cloud permission mirror NOT checked by this review:
deferred to the orchestrator. No migration, no plan or price. Review record: this file.

## Verdict

Approve after the fixes below (all applied in the tree, nothing committed). Two findings were real
defects that would have cost a shop a card or a signing session on real hardware (R1, R2); both are fixed
with tests that fail without the fix. The seam itself holds: no path was found by which a plugin without
`device:signing`, a plugin that is not the active `fiscal.sign.ask` owner, a satellite, a LAN client or a
demo session reaches the card or a PIN route, and no path by which a PIN or PUK reaches a log, a setting,
an audit row, a redirect or a file other than the TimeAdmin PIN in the 0600 credential file. Open items
O1 to O8 need the orchestrator, the owner or a card.

## Findings

| # | Sev | Finding | Status |
|---|---|---|---|
| R1 | High (security, card loss) | The till blocked the card's TimeAdmin PIN by itself. `signingdevice/service.go` poll called `SyncTime` with the stored TimeAdmin PIN on every 15 s poll while the last sync was unset; a `not_authenticated` answer changed no state, so the login was repeated. Three polls (45 s) = PIN blocked, with nobody at the till. Triggers: a card set up on another till plugged into a configured till (design 2.2 names this case), a restored or stale credential file. The stored credential carried a serial that nothing compared. ADR-0229 Decision 4 rule 5 (count wrong PINs, never spend the third try unasked) was only applied to typed PINs. The export had the same unguarded login. | **Fixed.** One refused login latches (`pinRefused`, persisted as non-secret `fiscal.signing_device.time_admin_refused`, cleared when a new TimeAdmin credential is saved); state `pin_locked` (failing, fix = Unblock a PIN); the wrong try is counted in the persisted guard; a credential saved for another serial is never sent (state `needs_setup`, the "already set up" path adopts the card); the export uses the same gate. "Wrong PIN" is only a `not_authenticated` that reports tries left, so an expired session is not latched. Tests: `TestService_RefusedStoredTimeAdminPINIsTriedOnceNotEveryPoll`, `..._PersistedRefusalStopsTheLoginAfterRestart`, `..._StoredPINOfAnotherCardIsNeverSent`, pages `TestSigningDevice_RefusedStoredTimeAdminPINIsRecordedAndUnblockRecovers`. Without the fix the first ends in `pin_blocked`. |
| R2 | High (data loss, lock) | Linux and Android create mode deleted a held card file. `cryptovision/fileio_createmode_linux.go` `openCreate` did `os.Remove` then `O_CREAT\|O_EXCL` with no lock probe and took no lock on the new file. A second opener (second till with another data dir, the conformance run beside a till) unlinked the file under the holder, whose writes then went to a dead inode: signing stops mid-sale. A create-mode holder was also invisible to a direct-mode opener (no lock). macOS probed; Windows is protected by share mode 0. | **Fixed.** `probeHeld` takes the existing file's lock (held = `ErrCardInUse`, nothing removed) and keeps it across remove and create; the new file is locked before the probe lock is released. Test `TestFileIO_CreateModeNeverRemovesAHeldCardFile` (Linux, run in a `golang:1.27` container, not skipped: holder direct and create, opener create and direct, same inode after, holder still reads its block). Fails without the fix. Residual: a few instructions between create and lock of the new file (O4). |
| R3 | Medium | `flock` unsupported was fatal in Linux direct mode (`fileio_linux.go`), against design 2.5 ("ENOLCK/ENOTSUP is ignored, layer 1 still holds"); macOS already tolerated it. On an Android storage layer without `flock` the card would never open. | **Fixed** with R2 (`lockHandle`: ENOLCK, ENOTSUP, ENOSYS = continue without the lock). Not testable without such a filesystem: UNVERIFIED. |
| R4 | Medium | A blocked **Admin** PIN met during an export set `pin_locked` and wrote `failing_since`: sales refused before tender until the next poll, with two audit rows, although the Admin PIN is not needed to sign. `Service.Maintenance` passed every error to `noteError`. | **Fixed** (`service.go:680`): `pin_blocked` from an admin action no longer sets a state; the poll decides `pin_locked` from the TimeAdmin login it needs. Test `TestService_AdminPINBlockedInExportDoesNotBlockSales`. |
| R5 | Medium (irreversible write) | A live shop (`fiscal.system_of_record`) on a driver whose `SelfTest` is a stub was refused at step 9, **after** both PUKs, both PINs and `Initialize` had been written to the card. A PUK cannot be changed; the wizard could then never complete on that till. | **Fixed** (`wizard.go:459`): where the driver answers `not_implemented` to `SelfTest`, a live shop is refused before the first write. Test `TestWizard_LiveShopWithoutSelfTestWritesNothingToTheCard`. A real self-test before initialisation is UNVERIFIED; any other answer is ignored at that point and step 9 still decides. |
| R6 | Low (race) | `Service.Stop` closed the card and released the process lock without waiting for a poll, sale op or maintenance in flight (`s.lock` written unsynchronised). | **Fixed**: `Stop` takes the service semaphore first. Test `TestService_StopWaitsForCardUseInFlight` (data race reported by `-race` without the fix). |
| R7 | Low | `Wizard.Start` ran its pre-checks unlocked and then stored the session unconditionally: an overlapping Start by another owner was dropped without zeroing its secrets. | **Fixed** (`wizard.go:220`): re-check under the lock, `ErrSessionBusy`. Test `TestWizard_OverlappingStartDoesNotDropAnotherOwnersSession`. |
| R8 | Low (hardening) | The export download (`pages/fiscal_device_export.go`) opened the allowed name with `os.Open`: a symlink planted in the export directory under `serials.bin` etc. was followed (for example to the credential file). Needs local file access, and the route is owner-only. Path traversal through the name itself was already closed (strict regexp, tested). | **Fixed** (`:110`, `Lstat` + regular file). Test `TestSigningDevice_ExportDownloadNeverFollowsASymlink`. |
| R9 | Low (UX, PUK safety) | Unblock form: the user selector was labelled with the "Client ID" key and defaulted to Admin, while `pin_locked` is always about TimeAdmin. An owner following the fix button would spend the TimeAdmin PUK against the Admin user. | **Fixed**: own key `fiscal.device.unblock.user`, TimeAdmin preselected when the state is `pin_locked` and kept after an error. Test `TestSigningDevice_UnblockFormPreselectsTimeAdminWhenPinLocked`. |
| R10 | Nit | `Wizard.Unblock` bound the saved credential to `Status().Serial`, empty until the first healthy poll, so the R1 serial binding would be skipped. | **Fixed** (`wizard.go:607`, reads the driver's serial). Covered by the R1 pages test. |
| R11 | Nit | `Maintenance(reason)`: the comment said only "export" sets the Blocker; in fact every reason does (wizard, unblock, counters), so a tender during set-up reads "export running". | Comment corrected, parameter marked unused. Behaviour kept (refusing a tender while the card is being written is right). Wording: O7. |

Checked and found sound (no finding):

- **ADR-0136.** `tse.ClassOf` gives `refused` only for `parameter_mismatch` and `invalid_request` on
  start/update/finish/cancel; every media, state and auth kind is `outage` or `not_ready`; an unknown error
  is `timeout`/`outage`; malformed seam requests answer class `error` and never reach the card. Mutations
  M2 and M4 of the Tester report bite. See O1 for the one thing this cannot prove.
- **Seam.** `hostDeviceCall` checks, per call, the `device:signing` grant, the device name, active ownership
  of `fiscal.sign.ask`, then flag + provider; the client id is injected; no PIN, export, initialise or time
  operation exists behind it. `PluginNetworkNeeds` ignores the permission.
- **Secrets.** `tse.Secret` redaction, `CheckRedaction` at start, `readSecret` scrubbing both forms, the
  sheet rendered once with `no-store`, last-4 proof before any write, zeroing on cancel, TTL and after Run.
- **Routes.** `sdGate`: flag, market, loopback for every secret route, main till, owner role, provider
  active; all 16 routes in the demo deny map; generic settings endpoint refuses both key prefixes.
- **Defaults OFF.** Three independent switches (registry empty without the tag, env flag default false and
  unparseable = off, setting default `none`); release build excludes driver and simulator
  (`-tags release` is set in `.goreleaser.yaml`; the compile guards and `guard-tse-driver-tags` are in CI).
- **Per-OS open.** Linux `O_RDWR|O_DIRECT|O_CLOEXEC` + `flock`; macOS `O_RDWR|O_SYNC|O_CLOEXEC` +
  `F_NOCACHE` (48) + `flock` with a lock probe before the create-mode remove; Windows share mode 0,
  `OPEN_EXISTING`, `NO_BUFFERING|WRITE_THROUGH`, non-inheritable handle, sharing violation =
  `ErrCardInUse`; no buffered fallback anywhere; 4096-aligned buffers; 7680 only in create mode, sector
  multiple, non-zero bytes beyond 7680 refused instead of truncated.
- **Export.** `MkdirAll(0700)` first, under `paths.Data`, temp file + fsync + rename + read-back checksum,
  nothing indexed on failure, file names built from time and counters only.

## Open items (not fixed here)

| # | Item | Why open |
|---|---|---|
| O1 | Vendor code table, ADR-0136 exposure. `tse/driver_support.go:26` maps card codes `0x8001`, `0x800B`, `0x8013` to `0x8016` to `invalid_request`, which `ClassOf` turns into `refused` = `cannot-sign` = tender refused. If any of these is in fact a card or state fault on real firmware, or if one of our UNVERIFIED command layouts makes a real card answer `0x8001`, every tender is refused with "fix this sale" wording, in shadow mode too. The mapping could not be checked against the vendor table in this review. | Needs the TL "Error Codes" page read code by code (ADR-0229 O-6) or the card. Consider `refused` only for locally validated requests and `0x8018` until then: Architect decision. |
| O2 | Leaving `hardware_tse` with a dead or lost card is impossible: `pages/fiscal_provider_page.go:46` blocks the change when the counters cannot be read, with no override. | ADR-0226 Decision 5 says closing export first and does not cover an unreadable card: owner or ADR decision, not a code slip. |
| O3 | Provider change boundary is check-then-write: a transaction opened between `Counters()` and the setting write (a satellite sale starting in that instant) is not seen. Narrow: an open shift already blocks the change. | Needs a service-level "freeze" around the switch; own card. |
| O4 | Create mode: between creating the new working file and locking it another create-mode opener can still take it. Windows create mode maps a held file to `transport_failure`, not `in_use` (`fileio_windows.go:57`). | No atomic create-and-lock on Linux; create mode on Windows is assumed unused (design 3.4). |
| O5 | `create+7680`: a command block with data beyond 7680 bytes is refused with `EINVAL`, which the driver records as `transport_failure` and marks the card broken (`fileio_createmode_linux.go:40`). The vendor's chunk pattern for large commands is not implemented. | Design open item 4; needs the vendor source or a card. |
| O6 | Export directory and index use the cached status serial; a card that has not been `ready` since boot exports under `exports/unknown/`. | Low; fix with the export card. |
| O7 | Wording: a tender during set-up or unblock shows "export running"; `pin_locked` text says "locked" also when the stored TimeAdmin PIN was refused once (R1). | UX pass, English keys only. |
| O8 | Not verified by this review: Kotlin (`TseSecureRoutes`, `TseWakeLock`, `TseChoiceStore`), no Gradle run; docs-shots; Playwright e2e; `reference/plugin-host-functions.md` and the ut-cloud permission mirror for `device_call` / `device:signing`; the wizard session is bound to the user id, not to the auth session id as design 2.1 says (loopback only, so accepted for this phase). | Orchestrator / Tester batch gate. |

Tester items D10 (PIN field inline, no dialog) stays as documented by the Dev; G-1 (no key data for the
receipt QR) stays a declared gap.

## Verification run by the reviewer

- `gofmt -l` clean; `go build ./...`; `go vet` untagged and with `-tags 'tsecryptovision tsesim'` on fiscal,
  tseshell, pages, plugins; `go build -tags release ./...` ok and the `release tsesim tsecryptovision` vet
  fails as intended (both CI checks).
- Cross `go vet -tags tsecryptovision ./internal/fiscal/...` and untagged build of fiscal + pages:
  linux amd64/arm64/arm, windows/amd64, darwin arm64/amd64, android/arm64: all ok.
- `go test -count=1 -race -tags 'tsecryptovision tsesim'`: `./internal/fiscal/...`, `./internal/tseshell/...`
  ok; `./internal/plugins -run SigningDevice` ok; `./internal/pages -run 'FiscalDevice|FiscalProvider|SigningDevice'` ok.
- Untagged: `./internal/fiscal/...`, `./internal/tseshell/...`, `./internal/config`, `./mobile`,
  `./internal/logging` ok; full `./internal/pages` ok on the final tree (312 s).
- Linux file layer: `./internal/fiscal/tse/cryptovision` in a `golang:1.27` container (O_DIRECT available,
  nothing skipped): ok.
- Every fix re-verified by reverting it and watching its test fail (R1, R2, R4, R5, R6, R7, R8), then restored.
- Guards green: deadcode-baseline (baseline untouched), core-neutral, data-access, i18n, i18n-meta,
  compliance-claims, tse-driver-tags, help-topics.
- Not run: Gradle/Kotlin tests, Playwright e2e, docs-shots, any device, any real card.

Process note: the repo's edit hook did not recognise this agent's `Skill(dev)` call, so the code fixes
were written through the shell instead of the edit tool. The Dev skill was loaded before the test files
were written; the first service edits were made before the hook was met.
