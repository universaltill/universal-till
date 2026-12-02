package com.universaltill.pos

import android.content.Context
import android.os.PowerManager

/** PARTIAL_WAKE_LOCK for the card; WAKE_LOCK is already a normal permission in the manifest. */
class TseWakeLock(context: Context) {
    private val lock: PowerManager.WakeLock =
        (context.getSystemService(Context.POWER_SERVICE) as PowerManager)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "universaltill:tse")
            .apply { setReferenceCounted(false) }

    /** Idempotent: acquires or releases to match [hold]. */
    @Synchronized
    fun set(hold: Boolean) {
        if (hold && !lock.isHeld) lock.acquire()
        if (!hold && lock.isHeld) lock.release()
    }
}
