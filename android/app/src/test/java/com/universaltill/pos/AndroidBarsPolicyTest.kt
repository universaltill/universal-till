package com.universaltill.pos

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AndroidBarsPolicyTest {
    @Test fun ordinaryPagesShowBarsByDefault() {
        for (page in AndroidBarsPolicy.Page.entries) {
            assertFalse(AndroidBarsPolicy.hideSystemBars(page, false, false))
        }
    }

    @Test fun enabledSettingHidesBarsOnOrdinaryPages() {
        assertTrue(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.OTHER, true, false))
        assertTrue(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.MANAGER, true, false))
    }

    @Test fun selfOrderAlwaysStaysImmersive() {
        assertTrue(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.SELF_ORDER, false, false))
        assertTrue(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.SELF_ORDER, false, true))
    }

    @Test fun remoteUnlockLoginShowsBarsUntilWindowCloses() {
        assertFalse(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.MANAGER, true, true))
        assertTrue(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.MANAGER, true, false))
    }

    @Test fun unreadableSettingFailsOpen() {
        assertFalse(AndroidBarsPolicy.hideSystemBars(AndroidBarsPolicy.Page.OTHER, null, false))
    }
}
