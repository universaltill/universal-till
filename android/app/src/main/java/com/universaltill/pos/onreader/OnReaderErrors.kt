package com.universaltill.pos.onreader

import com.universaltill.pos.tap.StripeErrorMapper

/** Pure error mapping for the on-reader adapter (SDK error-code NAMES as strings, so it runs on the JVM). */
object OnReaderErrors {
    /**
     * A collect that failed to start or run. READER_BUSY (a separate server-driven till is using the reader) is
     * "could not start, nothing charged" (ADR-0235 D7), never a decline: the flow cancels the intent and reports it.
     */
    fun collectReason(code: String): String = if (code == "READER_BUSY") "reader_busy" else StripeErrorMapper.reason(code)
}
