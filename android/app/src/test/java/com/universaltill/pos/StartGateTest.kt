package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicInteger
import kotlin.concurrent.thread

/** ut-docs#8855: a failed start can be tried again, and two starts never run at once. */
class StartGateTest {
    private val gate = StartGate()

    @Test
    fun aFailedStartCanBeTriedAgainAndTheOldErrorIsGone() {
        assertTrue(gate.begin())
        gate.failed("too slow")
        assertEquals("too slow", gate.state.error)
        assertTrue(gate.begin())
        assertNull(gate.state.error)
        assertTrue(gate.state.starting)
        gate.succeeded("127.0.0.1:8080")
        assertEquals("127.0.0.1:8080", gate.state.address)
        assertNull(gate.state.error)
    }

    @Test
    fun aRunningStartOrServerIsNotStartedAgain() {
        assertTrue(gate.begin())
        assertFalse(gate.begin())
        gate.succeeded("127.0.0.1:8080")
        assertFalse(gate.begin())
    }

    /** A tap on "Try again" and the app coming to the front can arrive together. */
    @Test
    fun ofManyRetriesAtOnceOnlyOneStarts() {
        repeat(200) {
            val g = StartGate()
            g.begin()
            g.failed("x")
            val go = CountDownLatch(1)
            val wins = AtomicInteger()
            val threads = List(4) { thread { go.await(); if (g.begin()) wins.incrementAndGet() } }
            go.countDown()
            threads.forEach { it.join() }
            assertEquals(1, wins.get())
        }
    }

    @Test
    fun progressShowsOnlyWhileStartingAndANewStartForgetsIt() {
        gate.begin()
        assertTrue(gate.progress(3, 12))
        assertEquals(3, gate.state.step)
        assertEquals(12, gate.state.steps)
        gate.failed("x")
        assertFalse(gate.progress(4, 12))
        assertEquals("x", gate.state.error)
        gate.begin()
        assertEquals(0, gate.state.steps)
        gate.succeeded("a")
        assertFalse(gate.progress(1, 1))
        assertEquals("a", gate.state.address)
    }
}
