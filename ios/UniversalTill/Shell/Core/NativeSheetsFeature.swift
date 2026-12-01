// The build's native-sheets switch (project.yml UT_NATIVE_SHEETS ->
// Info.plist UTNativeSheetsEnabled, ut-docs#7446 / #7453), one switch for the
// share-sheet and print-sheet bridges. Default NO everywhere and pinned NO in
// Release (scripts/ci/guard-ios-tap-to-pay-default-off.sh). Off means: no
// message handler is registered and no navigation policy is touched, so the
// web view behaves exactly as it did before the bridges existed.
import Foundation

enum NativeSheetsFeature {
    static func isEnabled(info: [String: Any]?) -> Bool {
        (info?["UTNativeSheetsEnabled"] as? String) == "YES"
    }
}
