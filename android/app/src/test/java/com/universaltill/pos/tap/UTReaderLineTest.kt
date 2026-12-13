package com.universaltill.pos.tap

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class UTReaderLineTest {
    @Test fun carriesClassCodeMessageAndApiError() {
        val l = UTReaderLine.of("connect", "TerminalException", "READER_BUSY", "reader is busy", "resource_missing", "No such location")
        for (w in listOf("connect failed", "TerminalException", "READER_BUSY", "reader is busy", "resource_missing", "No such location")) assertTrue(w, l.contains(w))
    }

    @Test fun neverCarriesASecretAndStaysOneBoundedLine() {
        val l = UTReaderLine.of("discover", "X", "C", "bad pi_1_secret_abc sk_test_12345 tmr_abc\nnext", null, "y".repeat(500))
        assertFalse(l.contains("_secret_abc") || l.contains("sk_test_12345") || l.contains("tmr_abc") || l.contains("\n"))
        assertTrue(l.length < 600)
    }
}
