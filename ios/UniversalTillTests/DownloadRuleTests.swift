import XCTest

final class DownloadRuleTests: XCTestCase {
    func testAttachmentHeaderIsADownload() {
        XCTAssertTrue(DownloadRule.isAttachment(contentDisposition: "attachment; filename=\"a.csv\""))
        XCTAssertTrue(DownloadRule.isAttachment(contentDisposition: "Attachment; filename=a.csv"))
        XCTAssertTrue(DownloadRule.isAttachment(contentDisposition: "  attachment"))
    }

    func testInlineAndMissingAreNot() {
        XCTAssertFalse(DownloadRule.isAttachment(contentDisposition: "inline"))
        XCTAssertFalse(DownloadRule.isAttachment(contentDisposition: "inline; filename=\"attachment.csv\""))
        XCTAssertFalse(DownloadRule.isAttachment(contentDisposition: nil))
        XCTAssertFalse(DownloadRule.isAttachment(contentDisposition: ""))
    }

    func testPlainNameIsKept() {
        XCTAssertEqual(DownloadRule.safeFilename("audit-2026.csv"), "audit-2026.csv")
    }

    func testTraversalKeepsOnlyTheLastComponent() {
        XCTAssertEqual(DownloadRule.safeFilename("../../x"), "x")
        XCTAssertEqual(DownloadRule.safeFilename("a/b.csv"), "b.csv")
        XCTAssertEqual(DownloadRule.safeFilename("a\\b.csv"), "b.csv")
    }

    func testEmptyOrNilBecomesExport() {
        XCTAssertEqual(DownloadRule.safeFilename(nil), "export")
        XCTAssertEqual(DownloadRule.safeFilename(""), "export")
        XCTAssertEqual(DownloadRule.safeFilename("   "), "export")
        XCTAssertEqual(DownloadRule.safeFilename("a/"), "export")
        XCTAssertEqual(DownloadRule.safeFilename(".."), "export")
    }

    func testLongNameIsCappedAt120() {
        let long = String(repeating: "a", count: 300) + ".csv"
        XCTAssertEqual(DownloadRule.safeFilename(long).count, 120)
    }

    func testLeadingDotsAreRemoved() {
        XCTAssertEqual(DownloadRule.safeFilename(".hidden.csv"), "hidden.csv")
        XCTAssertEqual(DownloadRule.safeFilename("...x"), "x")
    }

    func testColonsAndControlCharactersAreDropped() {
        XCTAssertEqual(DownloadRule.safeFilename("a:b.csv"), "ab.csv")
        XCTAssertEqual(DownloadRule.safeFilename("a\u{0}b\u{7}c.csv"), "abc.csv")
        XCTAssertEqual(DownloadRule.safeFilename("a\nb.csv"), "ab.csv")
    }
}
