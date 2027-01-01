# Android: "Take a Photo" opened the gallery

Independent review of `550bcedca` and `1e48c7a37` (release note only), base `2047ba9f8`, by an agent that did not
write it.

**Verdict: ship, as of `2678dd893` (round 3, at the end).** Android CI must be green
before the merge. Round 2 said: fix first, because the new test library stopped CI
and would have stopped the release.

Round 1 said: fix first. The cause and the fix in the app were right; two things
turned CI red, and one silent way to the gallery was left.

## Cause and fix

Confirmed. Without the `meta-data` entry `CaptureShotTest` fails with the same
`IllegalArgumentException`; with it, it passes. The paths resource in the
constructor is not enough for `getUriForFile`. The update provider has its entry.

## Findings

1. **High: the reader flavor's tests fail.** `src/reader/AndroidManifest.xml` removes
   `CaptureFileProvider` on purpose, but `CaptureShotTest` is in `src/test`, which
   the reader runs too. `testReaderDebugUnitTest`: 448 tests, 1 failed
   (`CaptureShotTest.kt:31`). `android-ci.yml:254` runs it. Skip the test when
   `BuildConfig.ON_READER_APP` is true. Do not add the provider to the reader: it
   never opens a picker or camera there (`MainActivity.kt:2406`).
2. **High: `guard-android-i18n.sh` fails.** `camera_failed` has no entry in
   `android/i18n/strings.meta.json` (`ci.yml:519`).
3. **Medium: permission refused is still a silent gallery.** `MainActivity.kt:461`
   opens the picker without a word. After "don't allow" for good, Android asks no
   more, so every tap on "Take a Photo" opens the gallery: the same picture as the
   fault fixed here. The changelog and the release note promise that the till says
   so. Show a message there too, best one that names the camera permission.
4. **Medium: Robolectric's Android jar is not covered by the retry.** It is fetched
   from Maven Central while the tests run, not by `resolveBuildDependencies`. Tried
   with a local server that answers 429: the test fails, and `gradle-net-retry.sh`
   says "not a network failure, no retry", because the log also says "There were
   failing tests". Fetch the jar as a normal Gradle dependency in the download step
   and run Robolectric offline from that folder.
5. **Low: translations.** The repository rule is English keys only in code changes;
   the others come from Weblate. The guard does not refuse them. Turkish and Persian
   read well. Arabic is understandable; "تعذّر فتح الكاميرا" would match the
   neighbouring messages better than "لم تفتح الكاميرا".

## Other ways to the gallery

| Case | Result (read in the code, unless said) |
|---|---|
| Rotation | the activity is kept (`configChanges`) |
| Activity recreated or process ended while the camera is open | no gallery; the photo is dropped and the page loads again. Older behaviour |
| Permission refused | gallery, silent: finding 3 |
| No camera app | message, then the picker. The text is true in this case too |
| Screen pinned | Android may block the camera without an error; then nothing opens. Older behaviour, not tried on a device; the item form is not on the self-order kiosk |
| Play, universal, arm64, Tap to Pay build | `CaptureShotTest` passes in all four (run) |
| Reader | returns before camera and picker |

## Also checked

- The manifest goldens of arm64, universal, armv7 and play match. The other Android,
  release-note, date and naming guards pass.
- Java 17, as in CI, is enough: the test is fixed to Android 14 (`sdk = [34]`).
  Android 16 would need Java 21.
- The release workflow builds no unit tests, so the Android jar cannot stop a
  release. Its download step does fetch the new test libraries.

Not done: no tablet was touched. Changes made on purpose were in a scratch copy.

## Round 2: `9bc131ee6`

1. **High: the download step now depends on a 151 MB test jar that Maven Central
   refuses.** CI run 53204144048, job "compile": `android-all-instrumented` answered
   429 in all five tries, and it was the only file that failed. It is part of
   `resolveBuildDependencies`, which `release.yml:809` and `play-publish.yml:256` run
   too, although they run no unit tests. So a jar used by one test can stop a
   release. In round 1 the release could not be stopped by it.
   - Needed: the jar must not be in the release and Play download step.
   - Simplest, and no download at all: drop Robolectric and check in `android-ci.yml`
     that the merged manifest of each shipped flavor has the `captures` provider with
     its `FILE_PROVIDER_PATHS` entry. That catches this fault.
   - Or keep the test: a download step of its own in `android-ci.yml` only, with a
     cache for this one file. The first download can still be refused.

The five points of round 1:

| Point | Result |
|---|---|
| Reader | fixed: the test is skipped there, the run is green |
| Text descriptions | fixed: `guard-android-i18n.sh` passes |
| Permission refused | fixed: a message before the saved photos (read in the code) |
| Robolectric jar | works as built, but see 1 |
| Translations | fixed: English only |

Checked in a scratch copy:

- arm64, universal, Tap to Pay, reader and Play test tasks all get the folder, which
  was deleted before each run, and pass. Robolectric itself asked Maven for nothing.
- Nothing of Robolectric is in the packages. The release classpaths of arm64, armv7,
  universal and Play do not name it. The arm64 and universal debug APKs and the Play
  bundle hold the word once, from AndroidX AppCompat itself. The reader's release
  classpath was not listed.

## Round 3: `2678dd893`

The fault of round 2 is fixed. Nothing blocks.

- **The release builds when the mirror is down.** In a scratch copy the mirror was a
  dead address and the jar a version that is not on the machine. `robolectricJars`
  failed, as it must. `resolveBuildDependencies` passed, for the shops' builds and for
  Play (113 files). The task lists of the three release APKs and the Play bundle name
  no Robolectric task.
- **Nothing else comes from the mirror.** All dependencies were asked for again with
  the dead mirror: 0 requests to it, only Google and Maven Central. Plugins have their
  own list, which did not change.
- **The jar is the same file:** the SHA-1 of the copy in the build folder equals the one
  Maven Central publishes, and its size and MD5 equal the mirror's.
- **The manifest check passes on good manifests:** arm64, armv7 and universal release,
  Play release, and arm64 debug with Tap to Pay. It reads XML, so order and line breaks
  do not matter. It needs only Python, like the manifest checks beside it.

Low, can stay:

1. **The check can refuse a good manifest in one case.** It wants the paths entry from
   every provider with `grantUriPermissions="true"`, also one that is not a
   `FileProvider`. No library brings such a provider today. If one comes, android-ci
   fails first, on the pull request (`check-android-camera-provider.sh:32`).
2. **`play-publish.yml` does not run the check.** android-ci checks the same Play
   release manifest, so "every shipped build, also in the release" in the README is
   true for the APKs only.

Not checked: a photo with the real camera on a tablet.

## Tried on a device (by the author, not the reviewer)

Android 16 tablet, arm64 debug build with the fix, 1 January 2027: Take a Photo
asked for the camera, the system camera opened, the photo came back and was
saved on the item. Permission refused: the message, then the saved photos.
Before the fix, 0.50.2 on the same tablet opened the gallery. Not tried: a
category photo, a pinned screen.
