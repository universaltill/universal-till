package com.universaltill.pos.onreader

import com.universaltill.pos.BuildConfig
import com.universaltill.pos.tap.TapToPayPlatform
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

/**
 * ut-docs#7093 / ADR-0235: what the `reader` flavor is, and the SDK names the seam depends on (an SDK upgrade that
 * renames one fails here loudly, not on a shop's reader).
 */
class ReaderBuildTest {
    @Test fun readerFlavorConstants() {
        assertEquals("reader", BuildConfig.FLAVOR)
        assertTrue(BuildConfig.ON_READER_APP)
        assertEquals("reader", BuildConfig.INSTALL_CHANNEL)
        assertEquals("no update URL: Stripe deploys the app", "", BuildConfig.UPDATE_APK_URL)
        assertFalse(BuildConfig.TAP_TO_PAY_ENABLED)
        assertFalse(BuildConfig.READER_MODE_ENABLED)
        assertTrue(ReaderPlatform.sdkCompiledIn)
        assertFalse("the phone Tap to Pay adapter is the stub here", TapToPayPlatform.sdkCompiledIn)
    }

    private fun absent(name: String) {
        try {
            Class.forName(name, false, javaClass.classLoader)
            fail("$name must not be in the reader build")
        } catch (_: ClassNotFoundException) {
        }
    }

    private fun present(name: String) {
        Class.forName(name, false, javaClass.classLoader)
    }

    @Test fun noSelfUpdateAndNoPhoneTapToPaySdk() {
        absent("com.universaltill.pos.UpdateLogic")
        absent("com.universaltill.pos.InstallPreflight")
        absent("com.universaltill.pos.tap.StripeTerminalReader")
        absent("com.stripe.stripeterminal.taptopay.TapToPay")
    }

    @Test fun sdkContractNamesTheSeamUses() {
        present("com.stripe.stripeterminal.Terminal")
        present("com.stripe.stripeterminal.TerminalApplicationDelegate")
        present("com.stripe.stripeterminal.external.callable.AppsOnDevicesListener")
        present("com.stripe.stripeterminal.external.models.DiscoveryConfiguration\$AppsOnDevicesDiscoveryConfiguration")
        present("com.stripe.stripeterminal.external.models.ConnectionConfiguration\$AppsOnDevicesConnectionConfiguration")
        val codes =
            Class.forName("com.stripe.stripeterminal.external.models.TerminalErrorCode", false, javaClass.classLoader)
                .enumConstants!!.map { (it as Enum<*>).name }.toSet()
        // The names StripeErrorMapper / OnReaderErrors match on.
        for (n in listOf("CANCELED", "CANCELED_BY_READER", "READER_BUSY", "STRIPE_API_CONNECTION_ERROR", "SESSION_EXPIRED")) {
            assertTrue("TerminalErrorCode.$n is gone: update the mapper", n in codes)
        }
    }

    /** Only readerReal may import the Stripe SDK; the seam, the policy and the shell stay SDK-free. */
    @Test fun onlyTheClientImportsTheSdk() {
        val root = generateSequence(File("").absoluteFile) { it.parentFile }.first { File(it, "src/main").isDirectory }
        val offenders =
            listOf("src/main/java", "src/readerStub/java", "src/test/java")
                .map { File(root, it) }
                .flatMap { d -> d.walkTopDown().filter { it.isFile && it.extension == "kt" }.toList() }
                .filter { f -> f.readLines().any { it.startsWith("import com.stripe.") } }
        assertTrue("SDK imports outside readerReal/ttpReal: $offenders", offenders.isEmpty())
        val readerReal = File(root, "src/readerReal/java").walkTopDown().filter { it.isFile && it.extension == "kt" }
        val importing = readerReal.filter { f -> f.readLines().any { it.startsWith("import com.stripe.") } }.map { it.name }.toSet()
        assertEquals(setOf("StripeAppsOnDevicesClient.kt", "ReaderApplication.kt"), importing)
    }
}
