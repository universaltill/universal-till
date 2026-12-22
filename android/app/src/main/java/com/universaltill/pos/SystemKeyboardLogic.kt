package com.universaltill.pos

/**
 * Owner 2026-12-16: while the till page uses our own on-screen keyboard, the
 * system keyboard must never show next to it. Pure, so it runs on the JVM.
 */
object SystemKeyboardLogic {
    /** Hide the system keyboard when our keyboard is in use and the system one is (or may be) up. */
    fun shouldHide(blocked: Boolean, imeVisible: Boolean): Boolean = blocked && imeVisible
}
