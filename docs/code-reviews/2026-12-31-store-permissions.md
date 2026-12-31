# Review: what could make a store refuse the app

## The store release commit (cherry-pick of f21a8633f)

Read by someone who did not write it. No blocker.

- A production release has its own concurrency group and a job-level group, dry runs have theirs, and the clean-up job runs always.
- With no approval step left (#3223), a newer TestFlight or internal upload cancels a running older one. Accepted: the newer build replaces it. Starting an older version by hand would cancel a newer run. The comments now say this.
- The Play bundle had no overlay permission before either; that check is a fence.

## Permissions

- The microphone was asked for and never used since voice notes were removed (ut-docs#7817). Gone from the Android manifest, the iPhone texts and both web view permission handlers. Three checks refuse its return: the manifest guard, `check-aab.sh` and the iPhone text guard.
- **Goldens refreshed on purpose:** the only lines that left the four Android manifests are the two audio permissions and the microphone feature.
- The Bluetooth and location texts stay: the linked Stripe Terminal library needs them. They now say what they are for.

## Privacy manifest

- `PrivacyInfo.xcprivacy` is new. The reasons come from the calls found in the built binary; the data types come from the "built" rows of the data inventory. A check compares both, and the iOS build checks the manifest inside the app.
- Free disk space may not leave an iPhone for the reason we give (E174.1). Such log lines are now marked and left out of problem reports and of the check-in there.

## White strips on iPhone and iPad

The web view stays inside the safe area, so the strips showed the system background. They now take the page's own background colour, and the status bar text follows its brightness. Looked at on a fresh iPhone and a fresh iPad simulator, sale page and About, Light and Dark: strip and page have the same colour in all eight pictures.

## About

On iPhone, iPad and Android the page said that the device cannot open links and showed none, although the app opens them in the browser. The account deletion link is there now. The manual pictures of this page were retaken on Linux and came out byte for byte the same, so only their manifest changed.

## Not checked

- A real device. A page with a dark background, and turning the device.
- The Arabic, Persian and Turkish permission texts by a native reader.
- The encryption answer (`ITSAppUsesNonExemptEncryption`) is unchanged; the owner decides it.
