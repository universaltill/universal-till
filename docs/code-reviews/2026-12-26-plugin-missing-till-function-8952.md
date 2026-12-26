# Review record: a plugin version that needs a missing till function is not installed (ut-docs#8952)

**Independent review: approved** (2026-12-26, at `e01538e8487cac4d895908af400133caf68d73da`; only this record changed after it). Four low findings, none blocking, are on ut-docs#8955: a rare module form is let through, a test case for another result is missing, roll back by hand does not check, and a bad version that is already installed is not noticed.

## Why

The ADR-0287 trial with till v0.46.2 (ut-docs `code-reviews/2026-12-26-adr-0287-urgent-updates-trial.md`) showed: a version that imports a function the till does not have compiles, loads and is kept. The next card payment failed and the till locked on "payment outcome unknown".

universal-till#3188 closed part of it: the marketplace can choose a version for this till, and a plugin's CI can check `min_pos_version`. On the till itself nothing compared the module with the till, so a `min_pos_version` that is too low still got through.

## What changed

- `internal/plugins/missing_function.go`: reads the imports of the verified, not yet installed module and compares name and form with the functions this build registers (module `ut` and WASI). They come from the registration itself, not from `hostfunctions.json`.
- It runs in the two places that put a version on a till: `installBundleFile` (update by hand, download then install, follow the main till, urgent) and the file importer. Both run it before the running version is touched.
- The error is `ErrTillTooOld`. The manager reads the existing "This plugin version needs a newer version of the till … the version you have stays installed", and an additional till does not download it again until it restarts.
- `plugin_urgent.go`: the urgent path tried such an error again and again. It now waits with "It needs a newer version of Universal Till. Update the till first." This also covers `till_too_old` from the marketplace.

## Please look at

- A file that cannot be read as a module is not refused here. The loader handles it as before: an urgent one never reaches the switch, one installed by hand is marked broken.
- Going back to a stored version does not run the check. The urgent path must always be able to go back.
- The message says "update the till". For a function that no till has, an update would not help; the cloud refuses such a version at upload.
- No migration, no new text.

## Tests

Red first on main `7f12e88d`: each installed the version that cannot run.

- `missing_function_test.go`: by hand, from the store page, from a file; a missing function, another form, an unknown module, an import that is not a function, an unknown WASI call. The version that runs stays, and one that fits still installs.
- `plugin_urgent_test.go`: urgent, and an additional till with and without the urgent mark: old version kept and loaded, no second download, and for urgent the text on the Plugins page.
- The reader is compared with wazero on a real plugin module, and fed modules cut and damaged at every byte.
- By hand: the Stripe 1.16.7 module (6.3 MB, 16 till functions) passes; the check takes about 1 ms on a Mac.
