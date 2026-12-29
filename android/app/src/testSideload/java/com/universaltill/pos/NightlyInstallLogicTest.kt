package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class NightlyInstallLogicTest {
    @Test
    fun readyVersionMustBeAtLeastRequestedRelease() {
        assertFalse(UpdateLogic.readyIsAtLeast(490_000L, "0.50.0"))
        assertTrue(UpdateLogic.readyIsAtLeast(500_000L, "0.50.0"))
        assertTrue(UpdateLogic.readyIsAtLeast(510_000L, "0.50.0"))
        assertTrue(UpdateLogic.readyIsAtLeast(500_000L, "v0.50.0"))
        assertTrue(UpdateLogic.readyIsAtLeast(1L, "0.50.0-rc1"))
        assertTrue(UpdateLogic.readyIsAtLeast(1L, ""))
    }

    @Test
    fun nightUpdateStateRequiresSideloadAndroid12AndBothPermissions() {
        assertEquals("unsupported", UpdateLogic.nightUpdateState(30, false, true, true))
        assertEquals("unsupported", UpdateLogic.nightUpdateState(35, true, true, true))
        assertEquals("needs_reopen", UpdateLogic.nightUpdateState(31, false, false, false))
        assertEquals("needs_install", UpdateLogic.nightUpdateState(31, false, true, false))
        assertEquals("ready", UpdateLogic.nightUpdateState(35, false, true, true))
    }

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
