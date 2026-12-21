package com.universaltill.pos

import com.universaltill.pos.KioskPinLogic.Action
import com.universaltill.pos.KioskPinLogic.Page
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

// ADR-0251 follow-up (ut-docs#7999): Android asks to pin the app once per
// kiosk session, and that survives the Activity being recreated (a language
// change recreates MainActivity).
class KioskEntryStateTest {
    private fun enterKiosk(s: KioskEntryState) {
        assertEquals(Action.ENGAGE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
        s.pinned = true
    }

    @Test fun recreationKeepsTheEntrySoAndroidIsNotAskedAgain() {
        val s = KioskEntryState()
        enterKiosk(s)
        // setApplicationLocales() -> recreate(): finishing and changing configurations.
        assertFalse(s.onActivityDestroyed(finishing = true, changingConfigurations = true))
        assertTrue(s.pinned)
        assertTrue(s.logic.requestedThisEntry)
        assertEquals(Action.NONE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    @Test fun aSystemDestroyWithoutFinishKeepsTheEntry() {
        val s = KioskEntryState()
        enterKiosk(s)
        assertFalse(s.onActivityDestroyed(finishing = false, changingConfigurations = false))
        assertTrue(s.pinned)
        assertEquals(Action.NONE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    @Test fun aRealFinishEndsTheEntry() {
        val s = KioskEntryState()
        enterKiosk(s)
        assertTrue(s.onActivityDestroyed(finishing = true, changingConfigurations = false))
        assertFalse(s.pinned)
        assertFalse(s.logic.requestedThisEntry)
        assertEquals(Action.ENGAGE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }
}
