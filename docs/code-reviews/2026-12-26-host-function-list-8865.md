# Review record: list of plugin functions with their first till release (ut-docs#8865)

**Independent review: approved** (2026-12-26, at `eb6bd8931a0a01d2fad94fc570772bbf8050398b`; no change was asked for in the till code).

Steps 1, 2 and 4 of the approved design on ut-docs#8865: the list, the plugins' check, and what the till sends and refuses.

## What is new

- `internal/plugins/hostfunctions.json`: the 57 functions of module `ut`, each with its shape and the first release that has it in that shape.
- `hostfunctions_test.go`: the list matches what the till really registers; released entries (up to 0.46.1) are frozen by a checksum.
- `scripts/ci/guard-host-functions.sh`: before a tag is made, a new function must name exactly that release. It compares with the release before it.

- `scripts/plugin-ci/check-min-till.py`: the check for the plugins' CI. It reads the finished bundle and fails when `min_pos_version` is older than a function in its `.wasm` files. Plugin repositories carry exact copies of it and of the list. An empty minimum and the placeholder `1.0.0` count as "any till".

- The till sends its own version (`host_version`) when it asks for a download. A development build sends none; the marketplace then treats it as "not known".
- The till never replaces an installed plugin by an older version unless the user asked for exactly that version, or the installed one was withdrawn (`ErrNoNewerRelease`, "The marketplace has no newer version of this plugin for this till"). Compared on the downloaded, verified manifest, so a wrong answer of the marketplace cannot get around it. Nothing is changed on the till, and the unused bundle is deleted.
- `till_too_old` from the marketplace shows the existing "needs a newer version of the till" message and is not tried again and again.
- `internal/plugins/hostfunctions.json` is listed as a mirror of the marketplace's copy.

## How the versions were found

From the release tags, not from memory: for each of the plain `v0.x.y` tags the registered functions and their Go signatures were read, and the version is the first tag from which a function exists unchanged up to v0.46.1. No function was ever removed or changed its shape. The oldest tag is v0.10.0, so "0.10.0" means "that or older".

`oldest_counted_till` is 0.10.0. It is the strict choice: only functions every released till has count as "every till has it". Log, storage, HTTP and settings are among them.

## Tests

Red first: the list tests without the list, the guard test without the guard. The guard test covers a release that slips, a release that comes earlier, a function missing in the named release, a changed shape with and without a new version, a removed function, 0.46.10 after 0.46.9, and a pre-release tag. The frozen part has its own test for each kind of change.

Plugin check: 13 tests, red first, with modules built by hand and cut at every byte. Run on the latest bundle of all 23 published plugins (26 December 2026): it fails for Stripe 1.16.4 only, "payment_connect needs till 0.43.0, the manifest says 0.36.3", and passes for the other 22.

Till part: `installer_fitting_release_test.go` and `client_host_version_test.go`, red first: not back without being asked, back from a withdrawn version, the same through the store page, and the marketplace's `till_too_old`.

## Please look at

- The design said the till compares before it downloads. It compares after the download, on the signed manifest, because only that is proven. It costs one download in a rare case.
- After a release with new functions, `frozenThrough` and `frozenSum` must be moved by hand. Until then the release guard protects those entries.
- For a first release after a tag without the list, the guard knows only names, not shapes. v0.46.2 went out without the list, so this is the case for the next release only.
