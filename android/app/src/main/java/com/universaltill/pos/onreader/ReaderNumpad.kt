package com.universaltill.pos.onreader

/**
 * ut-docs#7093 / ADR-0235 D8: the in-app numeric keypad for enrolment codes, quantity and amount (the device may ship
 * no IME, OQ-6). Pure digit buffer so the keypad logic is JVM-testable; the view is the page's. Never carries a card
 * number or PIN: the cap is the longest join code, not a card length.
 */
class ReaderNumpad(private val maxLen: Int = MAX_LEN) {
    private val buf = StringBuilder()

    val value: String get() = buf.toString()

    fun press(key: Char): Boolean {
        if (key !in '0'..'9' || buf.length >= maxLen) return false
        buf.append(key)
        return true
    }

    fun backspace() {
        if (buf.isNotEmpty()) buf.setLength(buf.length - 1)
    }

    fun clear() = buf.setLength(0)

    companion object {
        const val MAX_LEN = 16
    }
}
