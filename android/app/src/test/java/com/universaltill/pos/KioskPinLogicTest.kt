package com.universaltill.pos

import com.universaltill.pos.KioskPinLogic.Action
import com.universaltill.pos.KioskPinLogic.Page
import com.universaltill.pos.KioskPinLogic.ResumeAction
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

// ut-docs#8000: ready gate, ask-once per kiosk entry, native escape.
class KioskPinLogicTest {
    @Test fun classifyExactAndSubtree() {
        assertEquals(Page.SELF_ORDER, KioskPinLogic.classify("/self-order"))
        assertEquals(Page.SELF_ORDER, KioskPinLogic.classify("/self-order/shop"))
        assertEquals(Page.OTHER, KioskPinLogic.classify("/self-orders"))
        assertEquals(Page.MANAGER, KioskPinLogic.classify("/login"))
        assertEquals(Page.MANAGER, KioskPinLogic.classify("/settings"))
        assertEquals(Page.MANAGER, KioskPinLogic.classify("/settings/display"))
        assertEquals(Page.OTHER, KioskPinLogic.classify("/"))
    }

    @Test fun notReadyReleasesAndNeverEngages() {
        val l = KioskPinLogic()
        assertEquals(Action.RELEASE, l.onPageFinished(Page.SELF_ORDER, ready = false, remoteUnlockOpen = false))
        assertFalse(l.requestedThisEntry)
    }

    @Test fun failedReadinessReadKeepsARequestedPin() {
        val l = KioskPinLogic()
        assertEquals(Action.ENGAGE, l.onPageFinished(Page.SELF_ORDER, true, false))
        assertEquals(Action.NONE, l.onPageFinished(Page.SELF_ORDER, ready = false, remoteUnlockOpen = false))
        assertTrue(l.requestedThisEntry)
    }

    @Test fun readyEngagesOncePerEntry() {
        val l = KioskPinLogic()
        assertEquals(Action.ENGAGE, l.onPageFinished(Page.SELF_ORDER, true, false))
        assertEquals(Action.NONE, l.onPageFinished(Page.SELF_ORDER, true, false))
        assertEquals(Action.NONE, l.onPageFinished(Page.SELF_ORDER, true, false))
    }

    @Test fun releaseStartsANewEntry() {
        val l = KioskPinLogic()
        l.onPageFinished(Page.SELF_ORDER, true, false)
        assertEquals(Action.RELEASE, l.onPageFinished(Page.OTHER, false, false))
        l.onRelease()
        assertEquals(Action.ENGAGE, l.onPageFinished(Page.SELF_ORDER, true, false))
    }

    @Test fun managerPagesLeaveStateAlone() {
        val l = KioskPinLogic()
        l.onPageFinished(Page.SELF_ORDER, true, false)
        assertEquals(Action.NONE, l.onPageFinished(Page.MANAGER, false, false))
        assertTrue(l.requestedThisEntry)
        assertEquals(Action.NONE, l.onPageFinished(Page.SELF_ORDER, true, false))
    }

    @Test fun remoteUnlockWindowNeverEngages() {
        val l = KioskPinLogic()
        assertEquals(Action.NONE, l.onPageFinished(Page.SELF_ORDER, true, true))
        assertFalse(l.requestedThisEntry)
    }

    @Test fun resumeWatchesUnconfirmedAndReassertsConfirmed() {
        val l = KioskPinLogic()
        assertEquals(ResumeAction.WATCH, l.onResume(intended = true, confirmed = false))
        assertEquals(ResumeAction.REASSERT, l.onResume(intended = true, confirmed = true))
        assertEquals(ResumeAction.RELEASE, l.onResume(intended = false, confirmed = false))
    }

    @Test fun bannerTapIsOneExplicitRequestEvenAfterAsking() {
        val l = KioskPinLogic()
        l.onPageFinished(Page.SELF_ORDER, true, false)
        assertTrue(l.onBannerTap(ready = true, intended = true))
        assertTrue(l.onBannerTap(ready = true, intended = true))
        assertFalse(l.onBannerTap(ready = false, intended = true))
        assertFalse(l.onBannerTap(ready = true, intended = false))
    }

    @Test fun handoffShownOncePerEntry() {
        val l = KioskPinLogic()
        assertTrue(l.onPinConfirmed())
        assertFalse(l.onPinConfirmed())
        l.onRelease()
        assertTrue(l.onPinConfirmed())
    }

    @Test fun escapeUrl() {
        assertNull(KioskPinLogic.escapeUrl(null))
        assertNull(KioskPinLogic.escapeUrl(""))
        assertNull(KioskPinLogic.escapeUrl("  "))
        assertEquals("http://127.0.0.1:8080/login?next=kiosk", KioskPinLogic.escapeUrl("127.0.0.1:8080"))
    }

    @Test fun escapeCornerEdges() {
        // 1000 px wide, 100 px corner: x >= 900 and y <= 100.
        assertTrue(KioskPinLogic.inEscapeCorner(900f, 100f, 1000, 100))
        assertTrue(KioskPinLogic.inEscapeCorner(999f, 0f, 1000, 100))
        assertFalse(KioskPinLogic.inEscapeCorner(899f, 50f, 1000, 100))
        assertFalse(KioskPinLogic.inEscapeCorner(950f, 101f, 1000, 100))
    }

    @Test fun escapeArmedWhilePinnedOrOnSelfOrder() {
        val l = KioskPinLogic()
        assertFalse(l.escapeArmed(false))
        assertTrue(l.escapeArmed(true))
        l.onPageFinished(Page.SELF_ORDER, false, false)
        assertTrue(l.escapeArmed(false))
        l.onPageFinished(Page.OTHER, false, false)
        assertFalse(l.escapeArmed(false))
    }
}
