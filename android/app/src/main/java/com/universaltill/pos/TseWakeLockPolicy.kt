package com.universaltill.pos

/**
 * The TSE card's own partial wake lock (separate from the LAN keep-awake
 * lock): held only while Go wants the shell (setting on AND hardware provider
 * AND a driver in this build) and a card volume is present. Pure, JVM-tested.
 * Whether the lock really keeps the card powered through Doze is hardware
 * gate H6 and unverified.
 */
object TseWakeLockPolicy {
    fun shouldHold(wanted: Boolean, cardPresent: Boolean): Boolean = wanted && cardPresent
}
