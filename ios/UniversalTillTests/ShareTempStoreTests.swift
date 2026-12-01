import XCTest

final class ShareTempStoreTests: XCTestCase {
    var root: URL!
    var store: ShareTempStore!

    override func setUp() {
        super.setUp()
        root = FileManager.default.temporaryDirectory.appendingPathComponent("ut-share-test-\(UUID().uuidString)")
        store = ShareTempStore(root: root)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: root)
        super.tearDown()
    }

    private func isUnderRoot(_ url: URL) -> Bool {
        url.standardizedFileURL.path.hasPrefix(root.standardizedFileURL.path + "/")
    }

    func testWriteLandsUnderRootWithTheNameAndBytes() throws {
        let file = try store.write(SharePayload(name: "a.csv", data: Data("x,y".utf8)))
        XCTAssertTrue(isUnderRoot(file))
        XCTAssertEqual(file.lastPathComponent, "a.csv")
        XCTAssertEqual(try Data(contentsOf: file), Data("x,y".utf8))
    }

    func testTwoWritesOfTheSameNameDoNotCollide() throws {
        let a = try store.write(SharePayload(name: "a.csv", data: Data("1".utf8)))
        let b = try store.write(SharePayload(name: "a.csv", data: Data("2".utf8)))
        XCTAssertNotEqual(a, b)
        XCTAssertEqual(try Data(contentsOf: a), Data("1".utf8))
    }

    func testRemoveDeletesTheFile() throws {
        let file = try store.write(SharePayload(name: "a.csv", data: Data("1".utf8)))
        store.remove(file)
        XCTAssertFalse(FileManager.default.fileExists(atPath: file.path))
    }

    func testPurgeAllEmptiesTheRoot() throws {
        _ = try store.write(SharePayload(name: "a.csv", data: Data("1".utf8)))
        _ = try store.write(SharePayload(name: "b.csv", data: Data("2".utf8)))
        store.purgeAll()
        let left = (try? FileManager.default.contentsOfDirectory(atPath: root.path)) ?? []
        XCTAssertEqual(left, [])
    }

    func testPurgeAllOnAMissingRootDoesNotCrash() {
        store.purgeAll()
    }

    func testTraversalNameStaysUnderRoot() throws {
        // SharePayload sanitises on decode, but the store is the last line.
        let file = try store.write(SharePayload(name: "../../escape.csv", data: Data("1".utf8)))
        XCTAssertTrue(isUnderRoot(file))
        XCTAssertEqual(file.lastPathComponent, "escape.csv")
    }

    func testNewDestinationIsUnderRootAndNamed() throws {
        let dest = try store.newDestination(named: "audit.csv")
        XCTAssertTrue(isUnderRoot(dest))
        XCTAssertEqual(dest.lastPathComponent, "audit.csv")
        XCTAssertFalse(FileManager.default.fileExists(atPath: dest.path), "the download writes it")
        XCTAssertTrue(FileManager.default.fileExists(atPath: dest.deletingLastPathComponent().path))
    }
}
