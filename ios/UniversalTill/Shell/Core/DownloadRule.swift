// Which responses become a native download, and what a downloaded file may
// be called (ut-docs#7446). The server names the file in Content-Disposition;
// that name is data from the page's origin, so it is reduced to a plain file
// name before it touches the disk.
import Foundation

enum DownloadRule {
    static let maxNameLength = 120

    static func isAttachment(contentDisposition: String?) -> Bool {
        guard let value = contentDisposition else { return false }
        let type = value.split(separator: ";", maxSplits: 1).first.map(String.init) ?? ""
        return type.trimmingCharacters(in: .whitespaces).lowercased() == "attachment"
    }

    /// The last path component only; no `/` `\` `:` or control characters; no
    /// leading dot; at most 120 characters; "export" when nothing is left.
    static func safeFilename(_ suggested: String?) -> String {
        let raw = suggested ?? ""
        let last = raw.split(omittingEmptySubsequences: false, whereSeparator: { $0 == "/" || $0 == "\\" })
            .last.map(String.init) ?? ""
        let cleaned = last.unicodeScalars.filter { scalar in
            scalar != ":" && !CharacterSet.controlCharacters.contains(scalar)
                && !CharacterSet.newlines.contains(scalar)
        }
        var name = String(String.UnicodeScalarView(cleaned)).trimmingCharacters(in: .whitespaces)
        while name.hasPrefix(".") { name.removeFirst() }
        name = name.trimmingCharacters(in: .whitespaces)
        if name.count > maxNameLength { name = String(name.prefix(maxNameLength)) }
        return name.isEmpty ? "export" : name
    }
}
