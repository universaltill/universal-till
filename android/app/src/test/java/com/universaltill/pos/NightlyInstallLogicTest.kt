package com.universaltill.pos

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class NightlyInstallLogicTest {
    @Test
    fun nightInstallNeedsApi31InstallPermissionAndReopenCapability() {
        assertTrue(UpdateLogic.canNightInstall(31, true, true))
        assertTrue(UpdateLogic.canNightInstall(35, true, true))
        assertFalse(UpdateLogic.canNightInstall(30, true, true))
        assertFalse(UpdateLogic.canNightInstall(31, false, true))
        assertFalse(UpdateLogic.canNightInstall(31, true, false))
    }

    @Test
    fun pendingUserActionMustBeAbandonedAndNeverCountAsSuccess() {
        assertTrue(UpdateLogic.shouldAbandonInstallStatus(1, 1, 0))
        assertFalse(UpdateLogic.shouldAbandonInstallStatus(0, 1, 0))
        assertTrue(UpdateLogic.shouldAbandonInstallStatus(-2, 1, 0))
    }
}
