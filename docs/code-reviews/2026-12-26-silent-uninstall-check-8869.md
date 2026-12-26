# Silent-install check waits for the uninstall (ut-docs#8869)

**Fault:** `msstore-submit`'s `silent-install` job failed by chance (v0.44.6, v0.45.0, v0.45.1, v0.46.1; passed on v0.44.5 and v0.46.0) with "registry key still present after uninstall". The uninstaller is right; the check looked 1 to 2 seconds too early.

**Cause:** NSIS finds ` _?=<dir>` (its waiting form) only unquoted. Our folder name holds a space, so the shell sends it quoted: the uninstaller copies itself to the temp folder, starts the copy without waiting and ends with success.

**Change:** `uninstall.exe /S` as Windows runs it, then wait up to 60 s for the registry key, `unitill-pos.exe` and `uninstall.exe` to be gone; a leftover fails by name.

**Test first:** two new stub cases, red before the fix: an uninstaller that ends before its work is done, and a leftover `uninstall.exe`.

**Also here (ut-docs#8701):** `e2e/playwright.docs.config.ts` starts the main till last, so the `alerts` help pictures are taken before its 30 s marketplace check. Reviewed as f6f9158e2.

**Not proven yet:** a run on a real Windows runner. The job runs only from `msstore-submit`.

**Independent review:** pending.
