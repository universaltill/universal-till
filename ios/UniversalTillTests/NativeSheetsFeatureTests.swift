import XCTest

/// The build's native-sheets switch (ut-docs#7446, #7453): Info.plist's
/// UTNativeSheetsEnabled is "YES" only on a local dev build; everything else
/// (absent, "NO", a typo, a different case) is off.
final class NativeSheetsFeatureTests: XCTestCase {
    func testYesTurnsItOn() {
        XCTAssertTrue(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": "YES"]))
    }

    func testNoIsOff() {
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": "NO"]))
    }

    func testAbsentKeyAndNilInfoAreOff() {
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: [:]))
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: nil))
    }

    func testOnlyTheExactStringYesCounts() {
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": "yes"]))
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": "true"]))
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": true]))
        XCTAssertFalse(NativeSheetsFeature.isEnabled(info: ["UTNativeSheetsEnabled": "$(UT_NATIVE_SHEETS_INFO)"]))
    }
}
