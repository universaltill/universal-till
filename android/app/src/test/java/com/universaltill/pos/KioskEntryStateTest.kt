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

    private val first = Any()
    private val second = Any()

    @Test fun recreationKeepsTheEntrySoAndroidIsNotAskedAgain() {
        val s = KioskEntryState()
        s.onActivityCreated(first)
        enterKiosk(s)
        // recreate() (setApplicationLocales): isFinishing=false, isChangingConfigurations=true.
        assertFalse(s.onActivityDestroyed(first, finishing = false, changingConfigurations = true))
        assertTrue(s.pinned)
        assertTrue(s.logic.requestedThisEntry)
        assertEquals(Action.NONE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    @Test fun finishingWhileChangingConfigurationsKeepsTheEntry() {
        val s = KioskEntryState()
        s.onActivityCreated(first)
        enterKiosk(s)
        assertFalse(s.onActivityDestroyed(first, finishing = true, changingConfigurations = true))
        assertTrue(s.pinned)
        assertTrue(s.logic.requestedThisEntry)
        assertEquals(Action.NONE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    @Test fun aSystemDestroyWithoutFinishKeepsTheEntry() {
        val s = KioskEntryState()
        s.onActivityCreated(first)
        enterKiosk(s)
        assertFalse(s.onActivityDestroyed(first, finishing = false, changingConfigurations = false))
        assertTrue(s.pinned)
        assertEquals(Action.NONE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    @Test fun aRealFinishEndsTheEntry() {
        val s = KioskEntryState()
        s.onActivityCreated(first)
        enterKiosk(s)
        assertTrue(s.onActivityDestroyed(first, finishing = true, changingConfigurations = false))
        assertFalse(s.pinned)
        assertFalse(s.logic.requestedThisEntry)
        assertEquals(Action.ENGAGE, s.logic.onPageFinished(Page.SELF_ORDER, ready = true, remoteUnlockOpen = false))
    }

    // Fable review S4: the old Activity's onDestroy can arrive after the new
    // one was created and engaged the kiosk. Only the current owner's real
    // finish ends the entry; a late destroy of the old one must not unpin.
    @Test fun aLateDestroyOfTheOldInstanceDoesNotEndTheNewEntry() {
        val s = KioskEntryState()
        s.onActivityCreated(first)
        s.onActivityCreated(second)
        enterKiosk(s)
        assertFalse(s.onActivityDestroyed(first, finishing = true, changingConfigurations = false))
        assertTrue(s.pinned)
        assertTrue(s.logic.requestedThisEntry)
        assertTrue(s.onActivityDestroyed(second, finishing = true, changingConfigurations = false))
        assertFalse(s.pinned)
    }
}
