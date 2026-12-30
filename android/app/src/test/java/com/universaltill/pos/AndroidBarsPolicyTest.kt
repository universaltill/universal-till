package com.universaltill.pos

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AndroidBarsPolicyTest {
    @Test fun ordinaryPagesShowBarsByDefault() {
        for (page in KioskPinLogic.Page.entries - KioskPinLogic.Page.SELF_ORDER) {
            assertFalse(AndroidBarsPolicy.hideSystemBars(page, false, false))
        }
    }

    @Test fun enabledSettingHidesBarsOnOrdinaryPages() {
        assertTrue(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.OTHER, true, false))
        assertTrue(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.MANAGER, true, false))
    }

    @Test fun selfOrderAlwaysStaysImmersive() {
        assertTrue(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.SELF_ORDER, false, false))
        assertTrue(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.SELF_ORDER, false, true))
    }

    @Test fun remoteUnlockLoginShowsBarsUntilWindowCloses() {
        assertFalse(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.MANAGER, true, true))
        assertTrue(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.MANAGER, true, false))
    }

    @Test fun unreadableSettingFailsOpen() {
        assertFalse(AndroidBarsPolicy.hideSystemBars(KioskPinLogic.Page.OTHER, null, false))
    }
}
