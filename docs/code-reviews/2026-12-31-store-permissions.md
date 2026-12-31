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

## Second review (31 Dec), "changes needed", all fixed with a failing test first

1. **Video from a file input.** With no `accept`, WebKit offers "Take Photo or Video"; recording without a microphone text ends the app.
   - The iPhone app now filters the one public property through which WebKit sets up its camera (`StillCamera.swift`, `UIImagePickerController.mediaTypes`): photos only, for every input on every page, plugin pages included. The iOS 16 and the current WebKit source both use it.
   - WebKit's own hook for file panels was not used: it exists from iOS 18.4 only (our lowest is 16.0) and does not say what the page accepts.
   - The two open inputs also name "any file" on iOS (`anyfileaccept`); elsewhere they stay without `accept`.
   - The guard refuses an input that admits video, one made by script, and an app that does not install the filter.
   - Tried on an iPhone simulator with a pretended camera: the old app opened the camera with photo and video, the new one with photo only, also with `accept` taken away and with `accept="video/*" capture`.
2. **Free disk space.** Errors about it now carry a mark (`diskspace.NewError`), and the log keeps every line with such an error on an iPhone, however deep it is wrapped. This covers the daily backup, the paused sales copy and, found in the search, four fiscal export lines.
3. **Promoting a release** looks for the TestFlight run by its name and starts it from main, so it no longer cancels a good upload.
4. **About on Android** shows the addresses under the links too.

## Third review (31 Dec), "approve", two small rests fixed

- A cloud restore that failed for lack of space told our server `disk`, from an iPhone too. The iPhone now sends `other` and still shows the real reason; other platforms are unchanged. Test first.
- The comment in `StillCamera.swift` now says that on early iOS 16 "Photo Library" passes the filter too and shows photos only there.

Left as it is: the till's own database keeps the text of a failed manual backup and the reason a sales copy is paused. That database leaves the till only inside the shop's encrypted backup.

## Not checked

- Taking a photo from a file input on a real iPhone: a simulator has no camera.

- A real device. A page with a dark background, and turning the device.
- The Arabic, Persian and Turkish permission texts by a native reader.
- The encryption answer (`ITSAppUsesNonExemptEncryption`) is unchanged; the owner decides it.
