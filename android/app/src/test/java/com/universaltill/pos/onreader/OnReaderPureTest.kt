package com.universaltill.pos.onreader

import com.universaltill.pos.BuildConfig
import com.universaltill.pos.tap.TapToPayCapability
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * ut-docs#7093 / ADR-0235: the pure on-reader rules, run in EVERY flavor's unit tests (src/test), so the shipped
 * flavors prove the flag is off and the guards hold for both values.
 */
class OnReaderPureTest {
    // --- default OFF -------------------------------------------------------------------------------------------------

    @Test fun onlyTheReaderFlavorHasTheFlagAndTheReaderChannel() {
        if (BuildConfig.FLAVOR == "reader") {
            assertTrue(BuildConfig.ON_READER_APP)
            assertEquals("reader", BuildConfig.INSTALL_CHANNEL)
            assertFalse("the phone Tap to Pay flag is never on with the reader", BuildConfig.TAP_TO_PAY_ENABLED)
            assertFalse("#6538 phone-as-reader mode is forced off", BuildConfig.READER_MODE_ENABLED)
        } else {
            assertFalse("${BuildConfig.FLAVOR} must never be the on-reader app", BuildConfig.ON_READER_APP)
            assertFalse(BuildConfig.INSTALL_CHANNEL == "reader")
        }
    }

    @Test fun nativeBarcodeDetectorIsRemovedOnTheReaderOnly() {
        assertTrue(ReaderPolicy.removesNativeBarcodeDetector(true))
        assertFalse(ReaderPolicy.removesNativeBarcodeDetector(false))
        assertTrue(ReaderPolicy.REMOVE_NATIVE_BARCODE_DETECTOR_JS.contains("delete window.BarcodeDetector"))
    }

    @Test fun readerPlatformIsCompiledInOnlyWithTheFlag() {
        assertEquals(BuildConfig.ON_READER_APP, ReaderPlatform.sdkCompiledIn)
    }

    // --- ReaderPolicy: every guard, both values ------------------------------------------------------------------

    @Test fun policyTurnsEveryPermissionBackedFeatureOffOnTheReaderOnly() {
        val guards: List<(Boolean) -> Boolean> =
            listOf(
                ReaderPolicy::allowsWakeLock, ReaderPolicy::allowsWifiLock, ReaderPolicy::allowsMulticastLock,
                ReaderPolicy::allowsLanMode, ReaderPolicy::allowsFilePicker, ReaderPolicy::allowsMicrophone,
                ReaderPolicy::allowsNotificationPermissionRequest, ReaderPolicy::allowsKioskLock,
                ReaderPolicy::registersKioskBridge, ReaderPolicy::registersTseShell,
                ReaderPolicy::registersBluetoothBridge, ReaderPolicy::registersKeepAwakeBridge,
            )
        guards.forEachIndexed { i, g ->
            assertFalse("guard $i must be off on the reader", g(true))
            assertTrue("guard $i must be unchanged elsewhere", g(false))
        }
        assertTrue(ReaderPolicy.keepsScreenOnWhileSaleOpen(true))
        assertFalse(ReaderPolicy.keepsScreenOnWhileSaleOpen(false))
    }

    @Test fun cameraIsAllowedOnTheReaderButNeverTheMicrophone() {
        assertTrue(ReaderPolicy.allowsCamera(true))
        assertTrue(ReaderPolicy.allowsCamera(false))
        assertFalse(ReaderPolicy.allowsMicrophone(true))
        assertTrue(ReaderPolicy.allowsMicrophone(false))
    }

    @Test fun policyDefaultsFollowTheBuildConstant() {
        assertEquals(!BuildConfig.ON_READER_APP, ReaderPolicy.allowsWakeLock())
        assertTrue(ReaderPolicy.allowsCamera())
        assertEquals(!BuildConfig.ON_READER_APP, ReaderPolicy.registersBluetoothBridge())
    }

    @Test fun channelCheckFailsClosedOnTheReader() {
        assertTrue(ReaderPolicy.channelIsAcceptable(onReaderApp = true, goChannel = "reader"))
        assertFalse("Go fell back to appstore", ReaderPolicy.channelIsAcceptable(onReaderApp = true, goChannel = "appstore"))
        assertFalse(ReaderPolicy.channelIsAcceptable(onReaderApp = true, goChannel = ""))
        assertTrue("other flavors are not checked", ReaderPolicy.channelIsAcceptable(onReaderApp = false, goChannel = "sideload"))
    }

    // --- reader settings links ------------------------------------------------------------------------------------

    @Test fun exactlyFourSettingsConstantsNoQueryNoFragment() {
        assertEquals(setOf("reader_settings", "network", "registration", "appearance"), ReaderSettingsTargets.names)
        assertEquals("stripe://settings/", ReaderSettingsTargets.urlFor("reader_settings"))
        assertEquals("stripe://settings/network/", ReaderSettingsTargets.urlFor("network"))
        assertEquals("stripe://settings/registration_code/", ReaderSettingsTargets.urlFor("registration"))
        assertEquals("stripe://settings/appearance/", ReaderSettingsTargets.urlFor("appearance"))
        for (n in ReaderSettingsTargets.names) {
            val u = ReaderSettingsTargets.urlFor(n)!!
            assertFalse(u.contains('?') || u.contains('#') || u.contains("bypass"))
        }
    }

    @Test fun anythingElseOpensNothing() {
        for (bad in listOf("", "stripe://settings/", "network/", "NETWORK", "network?bypass_admin_menu_passcode=1", "../network")) {
            assertNull(bad, ReaderSettingsTargets.urlFor(bad))
        }
        assertEquals("network", ReaderSettingsTargets.nameFromPath("/reader/open/network"))
        assertNull(ReaderSettingsTargets.nameFromPath("/reader/open/network/x"))
        assertNull(ReaderSettingsTargets.nameFromPath("/reader/open/"))
        assertNull(ReaderSettingsTargets.nameFromPath("/reader/opennetwork"))
        assertNull(ReaderSettingsTargets.nameFromPath("/x/reader/open/network"))
    }

    // --- shell cookie / open-settings / resume -------------------------------------------------------------------

    @Test fun cookieHeaderOnlyForGosSixtyFourHexValue() {
        val v = "a".repeat(64)
        assertEquals("ut_shell=$v; HttpOnly; SameSite=Strict", OnReaderShellLogic.cookieHeader(v))
        assertNull("empty = Go is not on the reader channel", OnReaderShellLogic.cookieHeader(""))
        assertNull(OnReaderShellLogic.cookieHeader(null))
        assertNull(OnReaderShellLogic.cookieHeader("a".repeat(63)))
        assertNull("no attribute injection", OnReaderShellLogic.cookieHeader("a".repeat(64) + "; Domain=x"))
        assertNull(OnReaderShellLogic.cookieHeader("A".repeat(64)))
        assertEquals("http://127.0.0.1:8080", OnReaderShellLogic.cookieUrl("127.0.0.1:8080"))
    }

    @Test fun launchOnlyOnGos204() {
        assertTrue(OnReaderShellLogic.mayLaunch(204))
        for (s in listOf(200, 302, 400, 401, 403, 404, 500, -1)) assertFalse("$s", OnReaderShellLogic.mayLaunch(s))
    }

    @Test fun formBodyOnlyForAllowlistedNames() {
        assertEquals("name=registration", OnReaderShellLogic.formBody("registration"))
        assertTrue(runCatching { OnReaderShellLogic.formBody("x&name=network") }.isFailure)
    }

    @Test fun openLinkPrefixAndResumeScriptMatchTheWebSide() {
        assertTrue(OnReaderShellLogic.isOpenLink("/reader/open/network"))
        assertFalse(OnReaderShellLogic.isOpenLink("/reader"))
        // web/public/reader.js exposes window.utReaderResume (dev-b contract).
        assertEquals("window.utReaderResume && window.utReaderResume()", OnReaderShellLogic.RESUME_JS)
    }

    // --- readiness (D7: SDK + Android 10 + online, never "connected") -------------------------------------------

    @Test fun readerReadinessIgnoresPhoneGates() {
        val ok = TapToPayCapability.evaluate(ReaderDeviceProbe.readerFacts(true, true, 29, true))
        assertTrue(ok.supported && ok.ready)
        val offline = TapToPayCapability.evaluate(ReaderDeviceProbe.readerFacts(true, true, 29, false))
        assertTrue(offline.supported)
        assertFalse(offline.ready)
        assertEquals(listOf("offline"), offline.needs)
        assertEquals("sdk_missing", TapToPayCapability.evaluate(ReaderDeviceProbe.readerFacts(true, false, 29, true)).reason)
        assertEquals("unsupported_android", TapToPayCapability.evaluate(ReaderDeviceProbe.readerFacts(true, true, 28, true)).reason)
        assertEquals("flag_off", TapToPayCapability.evaluate(ReaderDeviceProbe.readerFacts(false, true, 29, true)).reason)
    }

    // --- keypad ---------------------------------------------------------------------------------------------------

    @Test fun numpadTakesDigitsOnlyUpToItsCap() {
        val p = ReaderNumpad(maxLen = 4)
        assertTrue(p.press('1'))
        assertFalse(p.press('a'))
        "234".forEach { p.press(it) }
        assertFalse("capped", p.press('5'))
        assertEquals("1234", p.value)
        p.backspace()
        assertEquals("123", p.value)
        p.clear()
        assertEquals("", p.value)
    }
}
