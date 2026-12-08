package com.universaltill.pos.tap

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * ut-docs#7093 / ADR-0235 D7 rules (1)-(5): the handoff-aware gate for a reader whose card UI is another app
 * ([Reader.handsOffUi] = true). The last rows pin that the default reader (false: every phone) behaves as before.
 */
class HandoffGateTest {
    private class HandsOff(private val inner: FakeReader) : Reader by inner {
        override val handsOffUi: Boolean get() = true
    }

    private val sched = FakeScheduler()
    private val fake = FakeReader(sched)
    private val store = MemoryPendingStore()
    private val ends = mutableListOf<CollectEnd>()
    private var n = 0

    private fun engine(handsOff: Boolean) =
        TapToPayEngine(FakeProbe(readyFacts()), if (handsOff) HandsOff(fake) else fake, sched, store, MemoryDoneStore(), FakeUi())
            .also { it.onForeground() }

    private fun TapToPayEngine.pay(key: String = "k1") = collect(StartRequest("r${++n}", 500, "gbp", key), 60_000L) { ends += it }

    private fun refused() = (ends.last() as CollectEnd.Refused).token

    private fun verdict() = (ends.last() as CollectEnd.Verdict).result

    @Test fun rule1BridgeStaysRegisteredOnlyForHandsOffReaders() {
        assertTrue(engine(true).keepBridgeWhileBackground())
        assertFalse(engine(false).keepBridgeWhileBackground())
    }

    @Test fun rule2StopDuringALiveFlowKeepsTheGateCancelAndVerdictStillWork() {
        fake.autoCollect = null
        val e = engine(true)
        e.pay()
        e.onBackground() // the Stripe Reader app takes the screen
        assertTrue("capabilities still ready during the handoff", e.capability().ready)
        assertTrue("Go's Cancel reaches the flow", e.cancel("k1"))
        assertEquals(TapStatus.CANCELLED, verdict().status)
    }

    @Test fun rule2CollectResultDuringHandoffIsDelivered() {
        fake.autoCollect = null
        val e = engine(true)
        e.pay()
        e.onBackground()
        fake.collectCb!!(CollectOutcome.Collected)
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun resolveWorksDuringHandoff() {
        store.put(PendingRecord("r0", "old", "pi_0", PendingState.UNKNOWN, 500, "gbp"))
        val e = engine(true)
        e.onBackground()
        assertNull(e.resolve("old", Outcome.NOT_CHARGED))
    }

    @Test fun rule3SameKeyRetryRightAfterAFlowEndsWhileStoppedIsAccepted() {
        fake.autoCollect = null
        fake.autoConfirm = ConfirmOutcome.Declined("insufficient_funds")
        val e = engine(true)
        e.pay()
        e.onBackground()
        fake.collectCb!!(CollectOutcome.Collected)
        assertEquals(TapStatus.DECLINED, verdict().status)
        fake.autoCollect = CollectOutcome.Collected
        fake.autoConfirm = ConfirmOutcome.Succeeded(null, null, null)
        sched.advance(TapToPayEngine.HANDOFF_GRACE_MS - 1)
        e.pay()
        assertEquals("a retry within the grace window runs", TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun rule3GraceExpiryRefusesNotForeground() {
        fake.autoCollect = null
        val e = engine(true)
        e.pay()
        e.onBackground()
        fake.collectCb!!(CollectOutcome.Collected)
        sched.advance(TapToPayEngine.HANDOFF_GRACE_MS)
        e.pay("k2")
        assertEquals("not_foreground", refused())
    }

    @Test fun rule3OnStartAlwaysReopensTheGate() {
        fake.autoCollect = null
        val e = engine(true)
        e.pay()
        e.onBackground()
        fake.collectCb!!(CollectOutcome.Collected)
        e.onForeground()
        sched.advance(TapToPayEngine.HANDOFF_GRACE_MS * 2)
        e.pay("k2")
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun rule4IdleStopRefusesNotForeground() {
        val e = engine(true)
        e.onBackground() // the manager opened the reader's own settings
        e.pay()
        assertEquals("not_foreground", refused())
    }

    @Test fun rule5ActivityDestroyedMidFlowKeepsTheFlow() {
        fake.autoCollect = null
        val e = engine(true)
        e.pay()
        e.onBackground()
        e.onDestroy(isFinishing = true)
        assertTrue("nothing delivered yet: the flow is alive", ends.isEmpty())
        fake.collectCb!!(CollectOutcome.Collected)
        assertEquals(TapStatus.SUCCEEDED, verdict().status)
    }

    @Test fun defaultReaderStopClosesTheGateAtOnceAsBefore() {
        fake.autoCollect = null
        val e = engine(false)
        e.pay()
        e.onBackground()
        fake.collectCb!!(CollectOutcome.Collected)
        e.pay("k2")
        assertEquals("not_foreground", refused())
    }

    @Test fun defaultReaderDestroyFinishingAbortsTheFlowAsBefore() {
        fake.autoCollect = null
        val e = engine(false)
        e.pay()
        e.onDestroy(isFinishing = true)
        assertEquals(TapStatus.CANCELLED, verdict().status)
        assertEquals("app_closed", verdict().reason)
    }
}
