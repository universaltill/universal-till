import ObjectiveC
import UIKit
import UniformTypeIdentifiers

/// Every camera screen in this app takes photos only.
///
/// WebKit's file panel offers "Take Photo or Video" for any file input that
/// does not rule video out, on a plugin's page too. Recording asks for the
/// microphone, and an app without a microphone text is ended by iOS there.
/// WebKit has no public hook for that camera on our lowest iOS (the file panel
/// delegate is iOS 18.4 and later, and does not say what the page accepts), but
/// it always sets the camera up through this public property. "Choose File"
/// never passes here, so any file can still be chosen. "Photo Library" passes
/// here only on early iOS 16, where it then shows photos only.
enum StillCamera {
    private typealias Setter = @convention(c) (UIImagePickerController, Selector, NSArray) -> Void

    @MainActor static func install() { _ = installed }

    @MainActor private static let installed: Void = {
        let name = #selector(setter: UIImagePickerController.mediaTypes)
        guard let method = class_getInstanceMethod(UIImagePickerController.self, name) else { return }
        let original = unsafeBitCast(method_getImplementation(method), to: Setter.self)
        let photosOnly: @convention(block) (UIImagePickerController, NSArray) -> Void = { picker, _ in
            original(picker, name, [UTType.image.identifier] as NSArray)
        }
        method_setImplementation(method, imp_implementationWithBlock(photosOnly))
    }()
}
