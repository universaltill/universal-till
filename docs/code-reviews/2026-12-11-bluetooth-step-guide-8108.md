# Review: Bluetooth pairing step-by-step guide (ut-docs#8108, slice 4)

Pre-flight: docs-only change (help topic + docs-shots `en` topic hash); no Go, template or locale change, so build/lint/unit gates are unaffected. Guards run locally: guard-docs-shots, guard-help-topics, guard-help-drift (non-blocking warnings only: the de/fa/ar/tr translations now lag the new English section; they are re-translated through the help translation flow), guard-help-breadcrumbs, guard-help-terms, guard-compliance-claims, guard-competitor-naming, guard-mail-addresses, guard-fixed-dates, guard-private-repo-links, `go test ./internal/manual/` — all pass.

## Change
- `web/help/en/bluetooth-devices.md`: new section **Pair a scanner or scale, step by step** — nine steps, one action each, plain words, ending with a test scan; points iPhone/iPad users to the existing note and degraded-state messages to **Good to know**.
- `web/help/img/manifest.json`: `bluetooth-devices` `en` topic hash re-pinned (sha256 of the English file). fa/ar/tr have their own translated topics, so their hashes are unchanged. The screenshot depends only on the UI, which did not change.

## Review
Author: Opus (orchestrator, one-file docs slice). Independent reviewer: Sonnet subagent.

Findings — 0 major, 2 minor, 1 nit, all fixed:
1. minor — step 8 said "close the window" without naming the control; now "tap the **X** (**Close**) button" (`common.close`, icon-only close in `record_dialog.html`).
2. minor — "only managers or admins see it" was unproven; the menu tile is `VisibleIf: "settings"` → `canPerform(…, "settings")`, a runtime-editable role permission (manager/admin by default). Reworded to "You need a manager login (or an admin login)".
3. nit — step 3 now says "the **+** button".

Verified by the reviewer against code: every quoted label matches `en.json` and `bluetooth_devices.html` (Pair a device, Scan for devices, Pair, Scanner / keyboard, the in-dialog "Paired. …" via `say(T.pairedConfirm)`, the dialog staying open after a pair); step 9 matches the topic's exact-match scan text; the iOS pointer matches `bluetoothdevices.ios_system_pairing`; the manifest hash equals `sha256sum` of the file.
