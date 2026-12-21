# Review: Windows plugin import, close manifest.json before the rename (ut-docs#8605)

Date: 2026-12-21. Branch `fix/8605-windows-plugin-import`.

## What changed
`Importer.Import` deferred `manifest.json`'s Close to function return, after `os.Rename(tempDir, permanentDir)`. Windows refuses to rename a directory holding an open file, so a manual plugin import failed there. The manifest is now closed right after parsing. A `renameDir` seam (default `os.Rename`) lets the test check the manifest handle at the moment of the rename. The original dev-till wip also had a dev-only `cmd/devimport` helper and a 20x500 ms rename retry; neither ships (the retry masked a deterministic bug and would hold the plugin-tree lock for up to 10 s).

## Independent review (Fable)
0 BLOCKING. SHOULD-FIX, fixed: the test used `File.Stat` to detect the closed handle, which on Windows returns ERROR_INVALID_HANDLE rather than `os.ErrClosed`; it now uses `Seek`, which reports `os.ErrClosed` on every OS. Checked: no other handle inside the temp folder is open at rename time (extractors close every file, the verifier uses ReadFile, hashing reads the archive outside the folder). NIT noted: only the manifest handle is guarded by the test; a real Windows run of the package would catch any future handle.

## Tests (red, then green)
`go test ./internal/plugins/ -run TestImportClosesManifestBeforeRename`: red with the deferred close ("manifest.json still open when the plugin folder is renamed (Seek err = <nil>)"), green with the fix; all 43 `TestImport*` tests pass.
