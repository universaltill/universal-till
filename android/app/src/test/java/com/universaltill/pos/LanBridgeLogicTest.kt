package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Test

class LanBridgeLogicTest {
    private fun r(s: SleepProtection.Status, n: Int = 0) = SleepProtection.Result(s, emptyMap(), n)

    @Test fun protectedIsExact() = assertEquals("protected", LanBridgeLogic.sleepProtectionWire(r(SleepProtection.Status.PROTECTED)))

    @Test fun partialCarriesTheCount() = assertEquals("partial:3", LanBridgeLogic.sleepProtectionWire(r(SleepProtection.Status.PARTIAL, 3)))

    @Test fun partialCountIsAtLeastOne() = assertEquals("partial:1", LanBridgeLogic.sleepProtectionWire(r(SleepProtection.Status.PARTIAL, 0)))

    @Test fun unknownStaysUnknown() = assertEquals("unknown", LanBridgeLogic.sleepProtectionWire(r(SleepProtection.Status.UNKNOWN)))

    @Test fun notApplicable() = assertEquals("not_applicable", LanBridgeLogic.sleepProtectionWire(r(SleepProtection.Status.NOT_APPLICABLE)))
}
