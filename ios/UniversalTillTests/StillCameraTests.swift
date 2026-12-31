import UIKit
import UniformTypeIdentifiers
import XCTest

/// No camera screen in this app may record a video: iOS would ask for the
/// microphone, and the app has no text for that, so iOS would end it.
@MainActor
final class StillCameraTests: XCTestCase {
    override func setUp() async throws { StillCamera.install() }

    /// What WebKit's own file panel does for a file input that names no type.
    func testAVideoCameraBecomesAPhotoCamera() {
        let picker = UIImagePickerController()
        picker.mediaTypes = [UTType.image.identifier, UTType.movie.identifier]
        XCTAssertEqual(picker.mediaTypes, [UTType.image.identifier])
    }

    func testAPageThatWantsOnlyVideoGetsAPhotoCamera() {
        let picker = UIImagePickerController()
        picker.mediaTypes = [UTType.movie.identifier]
        XCTAssertEqual(picker.mediaTypes, [UTType.image.identifier])
    }

    func testInstallingTwiceChangesNothing() {
        StillCamera.install()
        let picker = UIImagePickerController()
        picker.mediaTypes = [UTType.image.identifier]
        XCTAssertEqual(picker.mediaTypes, [UTType.image.identifier])
    }

    /// The accept value the server writes on iOS (httpx.anyFileAccept) must
    /// still let the person choose any file, an unknown type included.
    func testTheAnyFileAcceptAdmitsEveryFileButNoVideoCamera() throws {
        let any = try XCTUnwrap(UTType(mimeType: "application/octet-stream"))
        for ext in ["db", "zip", "csv", "pdf", "unknownext", "mov", "jpg"] {
            let type = try XCTUnwrap(UTType(filenameExtension: ext))
            XCTAssertTrue(type.conforms(to: any), ext)
        }
        XCTAssertFalse(any.conforms(to: .image), "the panel would offer the camera")
        XCTAssertFalse(any.conforms(to: .movie), "the panel would offer the video camera")
    }
}
