package com.universaltill.pos.onreader

import android.app.Application
import com.stripe.stripeterminal.TerminalApplicationDelegate

/**
 * ut-docs#7093 / ADR-0235 D7: declared ONLY by the reader manifest overlay. The Apps on Devices SDK needs
 * TerminalApplicationDelegate.onCreate; there is no Tap to Pay process on this device, so no process check.
 * An init failure must never crash-loop the boot: it is swallowed here and surfaces as `not_ready` at the first payment
 * (the engine's capability check) and on the manager's diagnostics screen.
 */
class ReaderApplication : Application() {
    override fun onCreate() {
        super.onCreate()
        try {
            TerminalApplicationDelegate.onCreate(this)
        } catch (_: Throwable) {
            // Never crash-loop on a Stripe init error; the SDK stays uninitialised and readiness reports false.
        }
    }
}
