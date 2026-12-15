# Review: Android native strings get translator metadata, enforced by the guard (ut-docs#7501, slice 1)

**Card:** ut-docs#7501 (Language service 18f: Android shell native strings
through Weblate). Slice 1 of 6; the other slices stay listed on the card.

**Problem:** the Android shell's native strings
(`android/app/src/main/res/values/strings.xml`, 57 keys today) had no
translator metadata, so they could not become a Weblate surface the way
`web/locales/en.json` + `web/i18n-meta/en.meta.json` are (ADR-0160 §2-§4).

**What shipped:**
- `android/i18n/strings.meta.json`: every base key with `description`
  (where/when it is shown, read from `MainActivity`, `TillService`,
  `ReaderActivity`, `TapToPayShell`), `review` (`legal` on `tap_edu_body`
  and `tap_loc_rationale_body`), `placeholders` (one meaning per positional
  index) and `max_length` on the launcher/notification-channel labels. A
  subset of `en.meta.json`'s fields, which ut-translations'
  `i18n_map.unit_metadata` already reads.
- `scripts/ci/guard-android-i18n.sh`: new blocking rules: metadata file
  missing/unreadable or with a duplicate JSON key; base key without
  metadata; metadata for a key not in base (or marked
  `translatable="false"`); empty description; bad `review`; placeholder
  meanings not matching the base string; unknown field or bad `max_length`;
  English longer than `max_length`. One Java-Formatter-shaped positional
  regex (`%1$s`, `%1$.2f`, `%2$-5s`) is shared with the existing locale
  parity check; a bare `%s`/`%d` in a base string is refused; `%%`/`%n` are
  not placeholders. The metadata check now runs even with no `values-*`.
- `scripts/ci/guard-android-i18n_test.sh`: sandbox now also copies
  `android/i18n`; ~45 new cases asserting the exact message.
- `CLAUDE.md`: one line in the i18n section. ut-docs
  `reference/translation.md`: Android row + code-PR rule (separate ut-docs PR).

**Test first:** the new cases were added before the guard change; against
`main`'s guard 32 cases fail, with this branch all pass (re-run by the
orchestrator).

**Tester (Opus 5.5, `tester.md`): FAIL → fixed.** Guard/test sandbox clean
(tree hashes equal before/after), 24 mutants (16 caught by a named case, the
8 untested behaviours got cases in the fix round), CI wiring at `ci.yml`
build job. Bugs: B1 `status_failed` called debug-only (it is shown in every
build on a failed start); B2-B4 incomplete descriptions (`reader_request_btn`
gets ": <shop name>" appended, `app_name` is also notification/print/update
title, the Bluetooth lockdown text also shows when turning Bluetooth on);
B5/B6 test gaps and loose asserts; B7 duplicate-key message; B8 regex missed
`%1$.2f`. All fixed.

**Review (Opus 5.5, independent; code by Sonnet 5.5): approve after fixes.**
M1 = B1; M2 = B8 (fixed in both rules); L3 bare `%s` now refused; L5
duplicate key gets its own message + test; L6 = B2; L7 `unescaped_len`
counts `\n`, `\t`, `\uXXXX`, `\'`, `\"`, `\\` as one char (test 9 passes,
8 fails); nits: CLAUDE.md wording "a subset", currency example, empty
`<plurals>` + `max_length` no longer crashes. **Deferred to slice 2 (on the
card):** L4, ut-translations `i18n_map.py` does not recognise Java `%1$s`,
so Weblate would not flag a dropped placeholder; must be fixed before the
android surface is synced.

**Accepted:** `placeholders: []` is refused (omit the field when there are
none), same as any empty list; `unescaped_len` may over-count a string
wrapped in Android's outer quotes (none today).

**Exposure:** none: CI guard + a JSON file not packaged into the APK
(outside `res/`).

Pre-flight: guard-android-i18n.sh (57 keys described) and its _test.sh (all
pass), shellcheck scripts/ci/*.sh (0 issues), guard-ci-tests-sandboxed.sh,
guard-mail-addresses.sh, guard-private-repo-links.mjs green; no Go code
touched.
