import XCTest

final class SharePayloadTests: XCTestCase {
    func testAGoodPayloadDecodes() throws {
        let body: [String: Any] = ["name": "export.csv", "data": Data("a,b\n1,2\n".utf8).base64EncodedString()]
        let p = try XCTUnwrap(SharePayload.decode(body))
        XCTAssertEqual(p.name, "export.csv")
        XCTAssertEqual(String(data: p.data, encoding: .utf8), "a,b\n1,2\n")
    }

    func testNonDictionaryIsRefused() {
        XCTAssertNil(SharePayload.decode("print"))
        XCTAssertNil(SharePayload.decode(42))
        XCTAssertNil(SharePayload.decode([1, 2]))
    }

    func testMissingNameIsRefused() {
        XCTAssertNil(SharePayload.decode(["data": "YQ=="]))
    }

    func testMissingDataIsRefused() {
        XCTAssertNil(SharePayload.decode(["name": "a.csv"]))
    }

    func testWrongTypesAreRefused() {
        XCTAssertNil(SharePayload.decode(["name": 1, "data": "YQ=="]))
        XCTAssertNil(SharePayload.decode(["name": "a.csv", "data": 1]))
    }

    func testBadBase64IsRefused() {
        XCTAssertNil(SharePayload.decode(["name": "a.csv", "data": "%%%not base64%%%"]))
    }

    func testEmptyDataIsRefused() {
        XCTAssertNil(SharePayload.decode(["name": "a.csv", "data": ""]))
    }

    func testOverTheCapIsRefusedAtTheCapIsAccepted() {
        let at = Data(repeating: 65, count: 10).base64EncodedString()
        XCTAssertNotNil(SharePayload.decode(["name": "a.csv", "data": at], maxBytes: 10))
        let over = Data(repeating: 65, count: 11).base64EncodedString()
        XCTAssertNil(SharePayload.decode(["name": "a.csv", "data": over], maxBytes: 10))
    }

    func testTheDefaultCapIs50MiB() {
        XCTAssertEqual(SharePayload.defaultMaxBytes, 50 * 1024 * 1024)
    }

    func testTheNameIsMadeSafe() throws {
        let p = try XCTUnwrap(SharePayload.decode(["name": "../../etc/x.csv", "data": "YQ=="]))
        XCTAssertEqual(p.name, "x.csv")
    }
}
