// What the page hands the share bridge: {name, data: base64}. Decoding is the
// validation: anything but a dictionary with a string name and a non-empty,
// valid base64 string within the cap is refused (ut-docs#7446).
import Foundation

struct SharePayload {
    static let defaultMaxBytes = 50 * 1024 * 1024

    let name: String
    let data: Data

    static func decode(_ body: Any, maxBytes: Int = SharePayload.defaultMaxBytes) -> SharePayload? {
        guard let dict = body as? [String: Any],
              let name = dict["name"] as? String,
              let b64 = dict["data"] as? String, !b64.isEmpty else { return nil }
        // Refuse before decoding: base64 is 4 chars per 3 bytes.
        guard b64.utf8.count <= (maxBytes / 3 + 1) * 4 else { return nil }
        guard let data = Data(base64Encoded: b64), !data.isEmpty, data.count <= maxBytes else { return nil }
        return SharePayload(name: DownloadRule.safeFilename(name), data: data)
    }
}
