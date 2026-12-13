package com.universaltill.pos.onreader

import com.universaltill.pos.tap.CloudApi
import com.universaltill.pos.tap.CloudException
import com.universaltill.pos.tap.CollectEnd
import com.universaltill.pos.tap.CollectOutcome
import com.universaltill.pos.tap.ConfirmOutcome
import com.universaltill.pos.tap.DevicepayCodec
import com.universaltill.pos.tap.FakeProbe
import com.universaltill.pos.tap.FakeScheduler
import com.universaltill.pos.tap.FakeUi
import com.universaltill.pos.tap.IntentStatus
import com.universaltill.pos.tap.MemoryDoneStore
import com.universaltill.pos.tap.MemoryPendingStore
import com.universaltill.pos.tap.PendingRecord
import com.universaltill.pos.tap.PendingState
import com.universaltill.pos.tap.StartRequest
import com.universaltill.pos.tap.TapStatus
import com.universaltill.pos.tap.TapToPayEngine
import com.universaltill.pos.tap.TapToPayFlow
import java.util.concurrent.Executor
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * ut-docs#7093 / ADR-0235 D11: the on-reader payment decision table, end to end through the REAL engine and flow,
 * the real [AppsOnDevicesReader] and a scripted [FakeAppsOnDevices] (the SDK seam). Expected values are named per row.
 */
class AppsOnDevicesReaderTest {
    private class FakeCloud : CloudApi {
        var sessionError: String? = null
        var sessionAmount: Long? = null
        var sessionCurrency: String? = null
        val sessions = mutableListOf<String>()
        private var n = 0

        override fun connectionToken(): String = """{"secret":"pst_test"}"""

        override fun onboardingStatus(): String = """{"onboarded":true,"charges_enabled":true,"location_id":"tml_1"}"""

        override fun sessionCreate(amountMinor: Long, currency: String, key: String): String {
            sessions += key
            sessionError?.let { throw CloudException(it) }
            val id = "pi_${++n}"
            val amt = sessionAmount ?: amountMinor
            val cur = sessionCurrency ?: currency
            return """{"client_secret":"${id}_secret_x","amount_minor":$amt,"currency":"$cur"}"""
        }
    }

    private val sched = FakeScheduler()
    private val sdk = FakeAppsOnDevices().apply { initialised = true }
    private val cloud = FakeCloud()
    private val store = MemoryPendingStore()
    private val done = MemoryDoneStore()
    private val direct = MainPoster { it() }
    private val inline = Executor { it.run() }
    private val reader = AppsOnDevicesReader(sdk, cloud, sched, direct, inline)
    private val probe = FakeProbe(ReaderDeviceProbe.readerFacts(flagOn = true, sdkPresent = true, sdkInt = 29, online = true))
    private var engine = newEngine()

    private fun newEngine() = TapToPayEngine(probe, reader, sched, store, done, FakeUi()).also { it.onForeground() }

    private var seq = 0
    private val ends = mutableListOf<CollectEnd>()

    private fun pay(key: String = "k1", amount: Long = 1250, currency: String = "gbp", remainingMs: Long? = 60_000L) {
        sdk.expect(amount, currency)
        engine.collect(StartRequest("r${++seq}", amount, currency, key), remainingMs) { ends += it }
    }

    private fun last(): CollectEnd = ends.last()

    private fun verdict(): com.universaltill.pos.tap.TapResult = (last() as CollectEnd.Verdict).result

    private fun refused(): String = (last() as CollectEnd.Refused).token

    // --- approved / declined / cancelled -----------------------------------------------------------------------------

    @Test fun approvedPaymentSucceedsAndIsRememberedForItsKey() {
        pay()
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertEquals("pi_1", verdict().paymentIntentId)
        assertEquals("collect then confirm, separately", listOf("pi_1"), sdk.confirmed)
        assertNotNull("a success is persisted so the key is never charged twice", done.load("k1"))
        assertNull("no pending record is left behind", store.load("k1"))
        assertTrue(DevicepayCodec.result(verdict()).contains("\"approved\""))
    }

    @Test fun softDeclineIsDeclinedAndTheSameKeyRetriesOnTheSameIntent() {
        sdk.autoConfirm = ConfirmOutcome.Declined("insufficient_funds")
        pay()
        assertEquals(TapStatus.DECLINED, verdict().status)
        assertEquals("insufficient_funds", verdict().declineCode)
        sdk.autoConfirm = ConfirmOutcome.Succeeded("ch_2", null, null)
        pay()
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertEquals("the retry reuses the declined intent: one session only", listOf("k1"), cloud.sessions)
        assertEquals(listOf("pi_1", "pi_1"), sdk.collected)
    }

    @Test fun hardDeclineIsDeclinedNeverUnknown() {
        sdk.autoConfirm = ConfirmOutcome.Declined("stolen_card")
        pay()
        assertEquals(TapStatus.DECLINED, verdict().status)
        assertEquals("declined_by_issuer", verdict().reason)
        assertEquals("stolen_card", verdict().declineCode)
    }

    @Test fun customerCancelOnTheReaderCancelsTheIntent() {
        sdk.autoCollect = CollectOutcome.Cancelled(byCustomer = true)
        pay()
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("customer_cancelled", verdict().reason)
        assertEquals("the intent is cancelled once", listOf("pi_1"), sdk.cancelled)
        assertTrue(DevicepayCodec.result(verdict()).contains("\"customer\""))
    }

    @Test fun cashierCancelReachesTheCollectAndAnswersWithTheNativeVerdict() {
        sdk.autoCollect = null
        pay()
        assertTrue("Go's Cancel(key) is accepted while collecting", engine.cancel("k1"))
        assertEquals(1, sdk.collectCancels)
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("operator_cancelled", verdict().reason)
        assertEquals(listOf("pi_1"), sdk.cancelled)
    }

    @Test fun cancelForAnotherKeyDoesNothing() {
        sdk.autoCollect = null
        pay()
        assertFalse(engine.cancel("other"))
        assertTrue(ends.isEmpty())
    }

    @Test fun noTapTimesOutAsCancelledNothingCharged() {
        sdk.autoCollect = null
        pay()
        sched.advance(TapToPayFlow.COLLECT_WINDOW_MS)
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("timeout", verdict().reason)
        assertTrue("never confirmed", sdk.confirmed.isEmpty())
        assertEquals(listOf("pi_1"), sdk.cancelled)
    }

    @Test fun noTapWhoseCancelFailsIsUnknownNotCancelled() {
        sdk.autoCollect = null
        sdk.cancelOk = false
        pay()
        sched.advance(TapToPayFlow.COLLECT_WINDOW_MS)
        assertEquals(TapStatus.UNKNOWN, verdict().status)
    }

    @Test fun readerBusyAtCollectIsCouldNotStartNothingCharged() {
        sdk.autoCollect = CollectOutcome.Failed(OnReaderErrors.collectReason("READER_BUSY"))
        pay()
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("reader_busy", verdict().reason)
        assertTrue(sdk.confirmed.isEmpty())
    }

    // --- connection ---------------------------------------------------------------------------------------------

    @Test fun readerOwnedByAnotherSessionSaysBusy() {
        sdk.connectError = "READER_BUSY"
        pay()
        assertEquals("reader_busy", refused())
    }

    @Test fun readerThatRefusesTheConnectionSaysSo() {
        sdk.connectError = "UNEXPECTED_SDK_ERROR"
        pay()
        assertEquals("reader_connect_failed", refused())
        assertTrue("no intent was created", cloud.sessions.isEmpty())
    }

    @Test fun connectFailureIsLoggedWithItsSdkCode() {
        val lines = mutableListOf<String>()
        val r = AppsOnDevicesReader(sdk, cloud, sched, direct, inline, log = { lines += it })
        sdk.connectError = "UNEXPECTED_SDK_ERROR"
        r.ensureConnected { }
        assertTrue(lines.single().contains("UNEXPECTED_SDK_ERROR"))
        assertEquals("stripe UNEXPECTED_SDK_ERROR", r.lastConnectDetail)
    }

    @Test fun discoveryThatFindsNoReaderSaysSo() {
        sdk.connectError = "reader_error"
        pay()
        assertEquals("reader_not_found", refused())
        assertTrue("no intent was created", cloud.sessions.isEmpty())
    }

    @Test fun networkErrorAtConnectIsOffline() {
        sdk.connectError = "STRIPE_API_CONNECTION_ERROR"
        pay()
        assertEquals("offline", refused())
    }

    @Test fun sdkInitFailureIsNotReady() {
        sdk.initialised = false
        sdk.initOk = false
        pay()
        assertEquals("not_ready", refused())
        assertEquals(0, sdk.connectCalls)
    }

    @Test fun connectThatNeverAnswersEndsByTheFlowDeadlineNeverHangs() {
        sdk.connectHang = true
        pay()
        sched.advance(TapToPayFlow.HARD_DEADLINE_MS)
        assertEquals("offline", refused())
        sched.advance(60_000L)
        assertEquals("the stuck discovery is aborted", 1, sdk.connectCancels)
    }

    @Test fun connectsOnceAndReconnectsOnlyAfterTheSdkSaysDisconnected() {
        pay(key = "a")
        pay(key = "b")
        assertEquals("connected once for two payments", 1, sdk.connectCalls)
        sdk.dropConnection()
        pay(key = "c")
        assertEquals("a disconnect (reboot) reconnects lazily on the next payment", 2, sdk.connectCalls)
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun sdkSaysNotConnectedWithoutACallbackStillReconnects() {
        pay(key = "a")
        sdk.connectedNow = false // the reader went away and no onDisconnect arrived
        pay(key = "b")
        assertEquals("the SDK's own state is re-checked on every payment", 2, sdk.connectCalls)
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun connectionTokenOrSessionFailureIsRefusedNothingCreated() {
        cloud.sessionError = "offline"
        pay()
        assertEquals("offline", refused())
        cloud.sessionError = "boom"
        pay(key = "k2")
        assertEquals("not_ready", refused())
        assertTrue(sdk.collected.isEmpty())
    }

    // --- retrieve decision table (IntentDecision) --------------------------------------------------------------

    @Test fun intentAlreadySucceededIsReportedPaidNeverCollectedAgain() {
        sdk.retrieveStatus = IntentStatus.SUCCEEDED
        pay()
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertTrue(sdk.collected.isEmpty())
    }

    @Test fun intentAlreadyCanceledIsRefusedSoThePageUsesANewKey() {
        sdk.retrieveStatus = IntentStatus.CANCELED
        pay()
        assertEquals("intent_canceled", refused())
    }

    @Test fun amountMismatchOnAnUntouchedIntentIsAPlainRefusal() {
        sdk.retrieveAmount = 999
        pay(amount = 1250)
        assertEquals("not_ready", refused())
        assertTrue("never collected", sdk.collected.isEmpty())
    }

    @Test fun cloudSessionAmountMismatchIsAPlainRefusal() {
        cloud.sessionAmount = 1
        pay(amount = 1250)
        assertEquals("not_ready", refused())
    }

    @Test fun currencyMismatchIsAPlainRefusal() {
        sdk.retrieveCurrency = "eur"
        pay(currency = "gbp")
        assertEquals("not_ready", refused())
    }

    @Test fun amountMismatchOnAMovedIntentIsUnknownNeverDeclined() {
        sdk.retrieveStatus = IntentStatus.SUCCEEDED
        sdk.retrieveAmount = 999
        pay(amount = 1250)
        assertEquals(TapStatus.UNKNOWN, verdict().status)
        assertEquals("amount_mismatch", verdict().reason)
    }

    @Test fun processingIntentIsUnknown() {
        sdk.retrieveStatus = IntentStatus.OTHER
        pay()
        assertEquals(TapStatus.UNKNOWN, verdict().status)
        assertEquals("outcome_unknown", verdict().reason)
    }

    @Test fun readBackFailureIsUnknownWithTheKnownId() {
        sdk.retrieveFails = true
        pay()
        assertEquals(TapStatus.UNKNOWN, verdict().status)
        assertEquals("pi_1", verdict().paymentIntentId)
    }

    // --- reboot / late answers / process death -----------------------------------------------------------------

    @Test fun rebootMidPaymentThenLateSuccessIsDeliveredAndPersisted() {
        sdk.autoConfirm = null
        pay()
        sdk.dropConnection()
        sched.advance(TapToPayFlow.HARD_DEADLINE_MS)
        assertEquals("confirm began: unknown, never declined", TapStatus.UNKNOWN, verdict().status)
        assertEquals(PendingState.UNKNOWN, store.load("k1")?.state)
        sdk.confirmCb!!(ConfirmOutcome.Succeeded("ch_late", null, null))
        assertNotNull("the late success is persisted: the key is paid", done.load("k1"))
        // Go already has its verdict (exactly once); the same key asked again answers paid, never charges again.
        assertEquals(1, ends.size)
        pay()
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertEquals(1, cloud.sessions.size)
    }

    @Test fun duplicateKeyAfterSuccessAnswersPaidWithoutASecondCharge() {
        pay()
        pay()
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertEquals(listOf("k1"), cloud.sessions)
        assertEquals(1, sdk.confirmed.size)
    }

    @Test fun duplicateKeyWithADifferentAmountIsKeyMismatch() {
        pay()
        pay(amount = 1)
        assertEquals("key_mismatch", refused())
    }

    @Test fun processDeathAfterConfirmBeganBlocksThatKeyAsPendingAndOtherBasketsAsUnknownPending() {
        store.put(PendingRecord("r0", "k1", "pi_9", PendingState.CONFIRMING, 1250, "gbp"))
        engine = newEngine()
        pay(key = "k1")
        assertEquals("outcome_unknown", refused())
        pay(key = "k2")
        assertEquals("unknown_pending", refused())
        assertTrue(cloud.sessions.isEmpty())
    }

    @Test fun processDeathBeforeConfirmStartsAfreshNothingWasCharged() {
        store.put(PendingRecord("r0", "k1", "pi_9", PendingState.CREATED, 1250, "gbp"))
        engine = newEngine()
        pay(key = "k1")
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
        assertEquals(listOf("k1"), cloud.sessions)
    }

    @Test fun deadlineAlreadyCloseCancelsBeforeTheTapSheetOpens() {
        sdk.autoCollect = null
        pay(remainingMs = TapToPayEngine.DEADLINE_MARGIN_MS)
        sched.advance(0)
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("operator_cancelled", verdict().reason)
    }

    @Test fun deadlineDuringCollectCancelsInTimeForGo() {
        sdk.autoCollect = null
        pay(remainingMs = 10_000L)
        sched.advance(10_000L - TapToPayEngine.DEADLINE_MARGIN_MS)
        assertEquals(TapStatus.CANCELLED, verdict().status)
    }

    // --- error mapping ----------------------------------------------------------------------------------------------

    @Test fun collectErrorMapping() {
        assertEquals("reader_busy", OnReaderErrors.collectReason("READER_BUSY"))
        assertEquals("network", OnReaderErrors.collectReason("STRIPE_API_CONNECTION_ERROR"))
        assertEquals("reader_error", OnReaderErrors.collectReason("UNEXPECTED_SDK_ERROR"))
    }

    @Test fun theReaderIsHandsOff() {
        assertTrue(reader.handsOffUi)
        assertTrue(engine.keepBridgeWhileBackground())
    }
}
