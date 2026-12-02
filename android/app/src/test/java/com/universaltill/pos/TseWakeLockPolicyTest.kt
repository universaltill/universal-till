package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Test

class TseWakeLockPolicyTest {
    @Test fun heldOnlyWhenWantedAndACardIsPresent() {
        assertEquals(true, TseWakeLockPolicy.shouldHold(wanted = true, cardPresent = true))
        assertEquals(false, TseWakeLockPolicy.shouldHold(wanted = true, cardPresent = false))
        assertEquals(false, TseWakeLockPolicy.shouldHold(wanted = false, cardPresent = true))
        assertEquals(false, TseWakeLockPolicy.shouldHold(wanted = false, cardPresent = false))
    }
}
