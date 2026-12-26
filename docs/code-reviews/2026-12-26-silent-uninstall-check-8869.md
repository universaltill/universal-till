# Silent-install check waits for the uninstall (ut-docs#8869)

**Fault:** `msstore-submit`'s `silent-install` job failed by chance in 10 of 14 runs (v0.42.0 to v0.46.1; v0.42.0 failed and passed one minute later) with "registry key still present after uninstall". The uninstaller is right; the check looked 1 to 2 seconds too early.

**Cause:** NSIS finds ` _?=<dir>` (its waiting form) only unquoted. Our folder name holds a space, so the shell sends it quoted: the uninstaller copies itself to the temp folder, starts the copy without waiting and ends with success.

**Change:** `uninstall.exe /S` as Windows runs it, then wait up to 60 s for the registry key, `unitill-pos.exe`, `unitill-desktop.exe` and `uninstall.exe` to be gone; a leftover fails by name.

**Test first:** two new stub cases, red before the fix: an uninstaller that ends before its work is done, and a leftover `uninstall.exe`.

**Also here (ut-docs#8701):** `e2e/playwright.docs.config.ts` starts the main till last, so the `alerts` help pictures are taken before its 30 s marketplace check. Reviewed as f6f9158e2.

**Not proven yet:** a run on a real Windows runner. The job runs only from `msstore-submit`.

**Independent review:** approved at 46e30c717 with two low findings, both fixed after it, test first: a registry that cannot be read no longer counts as "removed", and `unitill-desktop.exe` is checked too.
