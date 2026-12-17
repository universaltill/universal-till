package com.universaltill.pos

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Owner 2026-12-16: two keyboards during first-run setup on a tablet. */
class SystemKeyboardLogicTest {
    @Test
    fun hidesTheSystemKeyboardOnlyWhileOurKeyboardIsInUse() {
        assertTrue(SystemKeyboardLogic.shouldHide(blocked = true, imeVisible = true))
        assertFalse(SystemKeyboardLogic.shouldHide(blocked = true, imeVisible = false))
        // On-screen keyboard Off, or a page without osk.js: the device keyboard stays.
        assertFalse(SystemKeyboardLogic.shouldHide(blocked = false, imeVisible = true))
    }
}
