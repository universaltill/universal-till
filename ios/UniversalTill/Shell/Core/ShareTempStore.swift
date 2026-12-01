// Where a file waits for the share sheet (ut-docs#7446): the app's tmp
// directory, which iOS never puts in a device backup, one fresh directory
// per file so equal names never collide. Whatever the share completion did
// not remove is purged at the next launch.
import Foundation

final class ShareTempStore {
    private let root: URL

    init(root: URL = FileManager.default.temporaryDirectory.appendingPathComponent("ut-share")) {
        self.root = root
    }

    func write(_ payload: SharePayload) throws -> URL {
        let file = try newDestination(named: payload.name)
        try payload.data.write(to: file, options: .atomic)
        return file
    }

    func newDestination(named name: String) throws -> URL {
        let dir = root.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir.appendingPathComponent(DownloadRule.safeFilename(name))
    }

    /// Removes the file and its (now empty) per-file directory.
    func remove(_ file: URL) {
        let dir = file.deletingLastPathComponent()
        try? FileManager.default.removeItem(at: file)
        if dir.deletingLastPathComponent().standardizedFileURL == root.standardizedFileURL {
            try? FileManager.default.removeItem(at: dir)
        }
    }

    func purgeAll() {
        try? FileManager.default.removeItem(at: root)
    }
}
