package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Review 1220 S6: [TillWebView]'s onCheckIsTextEditor / onCreateInputConnection
 * had no automated test. A WebView cannot be built on the JVM (android.jar is a
 * stub), so the view delegates both answers and the page-start reset to
 * [SystemKeyboardBlock], which is tested here with the WebView's own answers
 * standing in as lambdas.
 */
class SystemKeyboardBlockTest {
    private val connection = Any() // stands in for Chromium's InputConnection

    @Test
    fun blockOffKeepsTheWebViewsOwnAnswers() {
        val block = SystemKeyboardBlock {}
        assertTrue(block.isTextEditor { true })
        assertFalse(block.isTextEditor { false })
        assertSame(connection, block.inputConnection { connection })
    }

    @Test
    fun blockOnIsNoTextEditorAndHasNoInputConnection() {
        var created = 0
        val block = SystemKeyboardBlock {}
        block.blocked = true
        assertFalse(block.isTextEditor { true })
        assertNull(block.inputConnection { created++; connection })
        assertEquals("the WebView is not even asked for a connection while blocked", 0, created)
    }

    @Test
    fun everyChangeRestartsInputOnceAndARepeatDoesNot() {
        var restarts = 0
        val block = SystemKeyboardBlock { restarts++ }
        block.blocked = true
        block.blocked = true
        assertEquals(1, restarts)
        block.blocked = false
        assertEquals(2, restarts)
    }

    @Test
    fun aNewPageStartsUnblockedUntilOskJsAsksAgain() {
        var restarts = 0
        val block = SystemKeyboardBlock { restarts++ }
        block.blocked = true
        block.onPageStarted()
        assertFalse(block.blocked)
        assertTrue(block.isTextEditor { true })
        assertSame(connection, block.inputConnection { connection })
        assertEquals("the reset makes Android re-ask for the focused field", 2, restarts)
        block.onPageStarted() // already open: nothing to restart
        assertEquals(2, restarts)
    }
}
