package com.universaltill.pos.onreader

import com.universaltill.pos.tap.Cancelable
import com.universaltill.pos.tap.CollectOutcome
import com.universaltill.pos.tap.ConfirmOutcome
import com.universaltill.pos.tap.IntentStatus

/**
 * ut-docs#7093 / ADR-0235 D4: the seam between our adapter and the Stripe Apps on Devices SDK, in plain Kotlin types.
 * Compiled into every flavor (no `com.stripe.*` import here); `readerReal` provides the only implementation that
 * imports the SDK, the unit tests provide [FakeAppsOnDevices]. Every callback is delivered on ONE thread (main).
 * The SDK has no combined collect+confirm call here on purpose: the engine's "died before confirm means nothing was
 * charged" rule depends on them being separate.
 */
interface AppsOnDevicesClient {
    /** Initialises the SDK once (connection-token provider already wired). false = init failed. Main thread. */
    fun init(): Boolean

    /** The SDK is initialised. Safe from any thread (the capability check reads it). */
    fun isInitialised(): Boolean

    /** The SDK reports a reader connected right now. */
    fun isConnected(): Boolean

    /** Discover the one built-in reader and connect to it. null = connected, else an SDK error-code name / token. */
    fun discoverAndConnect(cb: (String?) -> Unit): Cancelable

    /** The SDK says the reader went away (reboot, handoff loss). Replaces the previous listener. */
    fun setOnDisconnect(listener: () -> Unit)

    fun retrieve(clientSecret: String, cb: (RetrievedIntent) -> Unit)

    fun collect(intentId: String, cb: (CollectOutcome) -> Unit): Cancelable

    fun confirm(intentId: String, cb: (ConfirmOutcome) -> Unit): Cancelable

    fun cancel(intentId: String, cb: (Boolean) -> Unit)

    fun disconnect()
}

/** A PaymentIntent read back by client secret, or the read failing. Ids and status only: no card data. */
sealed class RetrievedIntent {
    data class Found(
        val id: String?,
        val status: IntentStatus,
        val amountMinor: Long,
        val currency: String,
        val latestChargeId: String?,
    ) : RetrievedIntent()

    object Failed : RetrievedIntent()
}
