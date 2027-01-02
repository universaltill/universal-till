# Review: TestFlight upload on Xcode 27 (iOS 27 SDK)

Apple accepted build 102.1 (0.50.3) with a warning, ITMS-90725: built with the
iOS 26.5 SDK; from April 2027 uploads must use the iOS 27 SDK.

- `ios-testflight.yml`: `macos-26` -> `xcode-27`; the SDK check refuses < 27.
- `ios-ci.yml`: comments only. Both jobs stay (older SDK, upload SDK).
- `scripts/ci/ios-testflight-workflow_test.sh` changed first: red on the image
  and on the SDK floor, then green.

Evidence before the change: `simulator-xcode27` was green on main in run
52911636338 (31 December). Not proven by CI: the signed archive and upload on
this image. That is proven by the first TestFlight run after the merge.

Independent review: SHIP. Four stale comments found and corrected.
