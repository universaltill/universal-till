package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** ADR-0228 Decision 4: the keep-awake status model and lock controller (JVM, fakes only). */
class SleepProtectionTest {
    private fun snap(
        serviceRunning: Boolean = true,
        wakeLockHeld: Boolean = true,
        wifiLockHeld: Boolean = true,
        multicastLockHeld: Boolean = true,
        charging: Boolean? = true,
        batteryPercent: Int? = 90,
        batteryOptExempt: Boolean? = true,
        screenStaysOn: Boolean = true,
    ) = SleepProtection.Snapshot(
        serviceRunning, wakeLockHeld, wifiLockHeld, multicastLockHeld,
        charging, batteryPercent, batteryOptExempt, screenStaysOn,
    )

    @Test
    fun everythingInPlaceIsProtected() {
        val s = SleepProtection.evaluate(snap())
        assertEquals(SleepProtection.Status.PROTECTED, s.status)
        assertEquals(0, s.needsAction)
    }

    @Test
    fun notExemptFromBatteryOptimisationIsPartial() {
        val s = SleepProtection.evaluate(snap(batteryOptExempt = false))
        assertEquals(SleepProtection.Status.PARTIAL, s.status)
        assertEquals(1, s.needsAction)
        assertEquals(SleepProtection.RowState.NEEDS_ACTION, s.rows.getValue(SleepProtection.Row.BATTERY_OPTIMISATION))
    }

    @Test
    fun unknownBatteryOptimisationIsNeverProtected() {
        val s = SleepProtection.evaluate(snap(batteryOptExempt = null))
        assertEquals(SleepProtection.Status.UNKNOWN, s.status)
        assertEquals(SleepProtection.RowState.CANNOT_CHECK, s.rows.getValue(SleepProtection.Row.BATTERY_OPTIMISATION))
    }

    @Test
    fun partialBeatsUnknownWhenSomethingIsDefinitelyWrong() {
        val s = SleepProtection.evaluate(snap(batteryOptExempt = null, wifiLockHeld = false))
        assertEquals(SleepProtection.Status.PARTIAL, s.status)
    }

    @Test
    fun onBatteryUnder30PercentNeedsAction() {
        val low = SleepProtection.evaluate(snap(charging = false, batteryPercent = 29))
        assertEquals(SleepProtection.RowState.NEEDS_ACTION, low.rows.getValue(SleepProtection.Row.CHARGER))
        val ok = SleepProtection.evaluate(snap(charging = false, batteryPercent = 63))
        // ux.md: Needs action only under 30% and not charging
        assertEquals(SleepProtection.RowState.DONE, ok.rows.getValue(SleepProtection.Row.CHARGER))
    }

    @Test
    fun unknownChargerIsCannotCheck() {
        val s = SleepProtection.evaluate(snap(charging = null))
        assertEquals(SleepProtection.RowState.CANNOT_CHECK, s.rows.getValue(SleepProtection.Row.CHARGER))
        assertEquals(SleepProtection.Status.UNKNOWN, s.status)
    }

    @Test
    fun missingLocksOrServiceOrScreenNeedAction() {
        for (bad in listOf(
            snap(serviceRunning = false),
            snap(wakeLockHeld = false),
            snap(wifiLockHeld = false),
            snap(screenStaysOn = false),
        )) {
            assertEquals(SleepProtection.Status.PARTIAL, SleepProtection.evaluate(bad).status)
        }
    }

    @Test
    fun deniedMulticastLockNeverBlocksProtection() {
        // ADR-0228: denial of the multicast lock never blocks pairing.
        val s = SleepProtection.evaluate(snap(multicastLockHeld = false))
        assertEquals(SleepProtection.Status.PROTECTED, s.status)
    }

    @Test
    fun offHasNoStatus() {
        assertEquals(SleepProtection.Status.NOT_APPLICABLE, SleepProtection.evaluate(snap(), lanModeOn = false).status)
    }

    @Test
    fun wifiLockModeIsHighPerfOnEveryLevelAndScreenOnFrom34() {
        assertEquals(SleepProtection.WifiLockKind.FULL_HIGH_PERF, SleepProtection.wifiLockKind(24))
        assertEquals(SleepProtection.WifiLockKind.FULL_HIGH_PERF, SleepProtection.wifiLockKind(36))
        assertFalse(SleepProtection.screenOffWifiDocumented(34))
        assertFalse(SleepProtection.screenOffWifiDocumented(36))
        assertTrue(SleepProtection.screenOffWifiDocumented(33))
    }

    @Test
    fun directBatteryPromptOnlyWhenThePermissionIsDeclared() {
        // Sideload / iMin manifest declares it; the Play manifest removes it.
        assertEquals(SleepProtection.BatteryAction.SYSTEM_PROMPT, SleepProtection.batteryAction(permissionDeclared = true))
        assertEquals(SleepProtection.BatteryAction.SETTINGS_SCREEN, SleepProtection.batteryAction(permissionDeclared = false))
    }
}

class KeepAwakeControllerTest {
    private class Fake(var denyAcquire: Boolean = false) : KeepAwakeController.Lock {
        override var isHeld = false
        var acquires = 0
        var releases = 0
        override fun acquire() {
            acquires++
            if (denyAcquire) throw RuntimeException("denied")
            isHeld = true
        }
        override fun release() { releases++; isHeld = false }
    }

    private fun controller(w: Fake = Fake(), f: Fake = Fake(), m: Fake = Fake()) =
        Triple(KeepAwakeController(w, f, m), listOf(w, f, m), Unit)

    @Test
    fun startsOffAndHoldsNothing() {
        val (_, locks, _) = controller()
        assertTrue(locks.none { it.isHeld })
    }

    @Test
    fun multicastFollowsTheServiceNotTheLanRole() {
        // I4: a satellite (LAN role OFF) still browses mDNS to find its main.
        val (c, locks, _) = controller()
        c.serviceStarted()
        assertTrue(c.multicastLockHeld)
        assertFalse(c.wakeLockHeld)
        assertFalse(c.wifiLockHeld)
        c.setLanMode(false)
        assertTrue("OFF must not release the multicast lock", c.multicastLockHeld)
        assertTrue(locks[0].isHeld.not() && locks[1].isHeld.not())
    }

    @Test
    fun onAcquiresWakeAndWifiOffReleasesThemButKeepsMulticast() {
        val (c, locks, _) = controller()
        c.serviceStarted()
        c.setLanMode(true)
        assertTrue(locks.all { it.isHeld })
        assertTrue(c.lanModeOn)
        c.setLanMode(false)
        assertFalse(c.wakeLockHeld)
        assertFalse(c.wifiLockHeld)
        assertTrue(c.multicastLockHeld)
    }

    @Test
    fun repeatedOnDoesNotReacquire() {
        val (c, locks, _) = controller()
        c.serviceStarted()
        c.setLanMode(true); c.setLanMode(true); c.serviceStarted()
        assertTrue(locks.all { (it as Fake).acquires == 1 })
    }

    @Test
    fun releaseAllIsOnDestroyPathAndIdempotent() {
        val (c, locks, _) = controller()
        c.serviceStarted()
        c.setLanMode(true)
        c.releaseAll(); c.releaseAll()
        assertTrue(locks.none { it.isHeld })
        assertFalse(c.lanModeOn)
    }

    @Test
    fun nothingIsAcquiredAfterReleaseAll() {
        // I8: the start thread (or a Go SyncLanMode during teardown) can call
        // setLanMode(true) after onDestroy; it must not take locks on a dead service.
        val (c, locks, _) = controller()
        c.releaseAll()
        c.setLanMode(true)
        c.serviceStarted()
        assertTrue(locks.none { it.isHeld })
        assertTrue(locks.all { (it as Fake).acquires == 0 })
        assertFalse(c.lanModeOn)
    }

    @Test
    fun aDeniedLockDoesNotStopTheOthersAndReportsNotHeld() {
        val denied = Fake(denyAcquire = true)
        val (c, locks, _) = controller(f = denied)
        c.serviceStarted()
        c.setLanMode(true)
        assertFalse(c.wifiLockHeld)
        assertTrue(c.wakeLockHeld)
        assertTrue(c.multicastLockHeld)
        assertTrue((locks[0]).isHeld && locks[2].isHeld)
    }

    @Test
    fun offAfterOnWithADeniedLockReleasesTheRest() {
        val (c, locks, _) = controller(w = Fake(denyAcquire = true))
        c.serviceStarted()
        c.setLanMode(true); c.setLanMode(false)
        assertFalse(c.wifiLockHeld)
        assertFalse(c.wakeLockHeld)
        assertTrue(locks[2].isHeld)
    }
}
