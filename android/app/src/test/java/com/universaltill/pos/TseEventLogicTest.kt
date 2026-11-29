package com.universaltill.pos

import com.universaltill.pos.TseEventLogic.Event
import org.junit.Assert.assertEquals
import org.junit.Test

class TseEventLogicTest {
    private val card = "/storage/ABCD-1234/Android/data/p/files"

    @Test fun mountedAndUsbAttachAskForAResolve() {
        assertEquals(Event.VOLUME_CHANGED, TseEventLogic.map(TseEventLogic.MEDIA_MOUNTED, "/storage/ABCD-1234", null))
        assertEquals(Event.VOLUME_CHANGED, TseEventLogic.map(TseEventLogic.USB_ATTACHED, null, null))
    }

    @Test fun usbDetachNeverFailsTheCardClosedByItself() =
        assertEquals(Event.VOLUME_CHANGED, TseEventLogic.map(TseEventLogic.USB_DETACHED, null, card))

    @Test fun removalOfTheCardsVolumeIsCardRemoved() {
        for (a in listOf(TseEventLogic.MEDIA_UNMOUNTED, TseEventLogic.MEDIA_EJECT, TseEventLogic.MEDIA_BAD_REMOVAL, TseEventLogic.MEDIA_REMOVED)) {
            assertEquals(a, Event.CARD_REMOVED, TseEventLogic.map(a, "/storage/ABCD-1234", card))
        }
    }

    @Test fun removalWithNoDataOrNoCurrentCardFailsClosed() {
        assertEquals(Event.CARD_REMOVED, TseEventLogic.map(TseEventLogic.MEDIA_EJECT, null, card))
        assertEquals(Event.CARD_REMOVED, TseEventLogic.map(TseEventLogic.MEDIA_EJECT, "/storage/X", null))
    }

    @Test fun anotherVolumeGoingAwayJustReresolves() =
        assertEquals(Event.VOLUME_CHANGED, TseEventLogic.map(TseEventLogic.MEDIA_UNMOUNTED, "/storage/EF01-5678", card))

    @Test fun prefixIsMatchedOnAPathBoundary() =
        assertEquals(Event.VOLUME_CHANGED, TseEventLogic.map(TseEventLogic.MEDIA_UNMOUNTED, "/storage/ABCD", card))

    @Test fun unknownActionsAreIgnored() {
        assertEquals(Event.IGNORE, TseEventLogic.map("android.intent.action.BOOT_COMPLETED", null, null))
        assertEquals(Event.IGNORE, TseEventLogic.map(null, null, null))
    }
}
