package com.universaltill.pos

/**
 * ADR-0229 Decision 3 (still Proposed; ships dark, ut-docs#7327): which
 * broadcast becomes which event for Go. Pure, so it runs on the JVM.
 *
 * USB attach/detach are used only as events (no USB permission, the device is
 * never opened) and only ask Go to re-resolve the path: a detach of an
 * unrelated USB device (printer, scanner) must not fail the card closed, and
 * Go closes the old card itself if the resolved path really disappeared.
 */
object TseEventLogic {
    enum class Event { IGNORE, VOLUME_CHANGED, CARD_REMOVED }

    const val MEDIA_MOUNTED = "android.intent.action.MEDIA_MOUNTED"
    const val MEDIA_UNMOUNTED = "android.intent.action.MEDIA_UNMOUNTED"
    const val MEDIA_EJECT = "android.intent.action.MEDIA_EJECT"
    const val MEDIA_BAD_REMOVAL = "android.intent.action.MEDIA_BAD_REMOVAL"
    const val MEDIA_REMOVED = "android.intent.action.MEDIA_REMOVED"
    const val USB_ATTACHED = "android.hardware.usb.action.USB_DEVICE_ATTACHED"
    const val USB_DETACHED = "android.hardware.usb.action.USB_DEVICE_DETACHED"

    val ACTIONS = listOf(MEDIA_MOUNTED, MEDIA_UNMOUNTED, MEDIA_EJECT, MEDIA_BAD_REMOVAL, MEDIA_REMOVED)
    val USB_ACTIONS = listOf(USB_ATTACHED, USB_DETACHED)

    /**
     * @param volumePath the mount point in the broadcast's data (e.g. `/storage/ABCD-1234`), if any
     * @param currentCardPath the app-specific directory Go is using, if any
     */
    fun map(action: String?, volumePath: String?, currentCardPath: String?): Event =
        when (action) {
            MEDIA_MOUNTED, USB_ATTACHED, USB_DETACHED -> Event.VOLUME_CHANGED
            MEDIA_UNMOUNTED, MEDIA_EJECT, MEDIA_BAD_REMOVAL, MEDIA_REMOVED ->
                if (volumePath != null && currentCardPath != null && !currentCardPath.startsWith(volumePath.trimEnd('/') + "/")) {
                    Event.VOLUME_CHANGED // some other volume went away: re-resolve, do not fail the card closed
                } else {
                    Event.CARD_REMOVED
                }
            else -> Event.IGNORE
        }
}
