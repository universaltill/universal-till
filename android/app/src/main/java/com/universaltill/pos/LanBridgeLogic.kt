package com.universaltill.pos

/**
 * ADR-0228 Decision 4 (ut-docs#7327): the wire strings the Go bridge
 * (`mobile.KeepAwakeBridge.SleepProtection`) reads. Pure, so it runs on the JVM.
 * Go treats anything it does not recognise as "unknown", and only an exact
 * "protected" ever renders as protected.
 */
object LanBridgeLogic {
    fun sleepProtectionWire(r: SleepProtection.Result): String =
        when (r.status) {
            SleepProtection.Status.PROTECTED -> "protected"
            SleepProtection.Status.PARTIAL -> "partial:${r.needsAction.coerceAtLeast(1)}"
            SleepProtection.Status.NOT_APPLICABLE -> "not_applicable"
            SleepProtection.Status.UNKNOWN -> "unknown"
        }
}
