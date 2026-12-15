package com.universaltill.pos.onreader

import com.universaltill.pos.tap.Cancelable
import com.universaltill.pos.tap.CollectOutcome
import com.universaltill.pos.tap.ConfirmOutcome
import com.universaltill.pos.tap.IntentStatus

/**
 * ut-docs#7093 / ADR-0235 D11: a scripted stand-in for the Stripe Apps on Devices SDK behind [AppsOnDevicesClient].
 * JVM only (src/testReader); the real client is StripeAppsOnDevicesClient. Each step answers at once with the scripted
 * value, or is parked (`null` script) so a test completes it later, late, or never.
 */
class FakeAppsOnDevices : AppsOnDevicesClient {
    var initOk = true
    var initialised = false
    var connectedNow = false

    /** null = connects; a string = the SDK error-code name; [connectHang] = never answers. */
    var connectError: String? = null
    var connectHang = false
    var connectCalls = 0
    var connectCancels = 0

    /** What retrieve finds. null amount/currency = what the sale asked for (filled by [expect]). */
    var retrieveStatus = IntentStatus.REQUIRES_PAYMENT_METHOD
    var retrieveAmount: Long? = null
    var retrieveCurrency: String? = null
    var retrieveFails = false
    var retrieveLatestCharge: String? = "ch_1"
    val retrieved = mutableListOf<String>()

    var autoCollect: CollectOutcome? = CollectOutcome.Collected
    var autoConfirm: ConfirmOutcome? = ConfirmOutcome.Succeeded("ch_1", null, null)
    var collectCb: ((CollectOutcome) -> Unit)? = null
    var confirmCb: ((ConfirmOutcome) -> Unit)? = null
    val collected = mutableListOf<String>()
    val confirmed = mutableListOf<String>()
    var collectCancels = 0

    var cancelOk = true
    val cancelled = mutableListOf<String>()
    var disconnects = 0

    private var onDisconnect: () -> Unit = {}
    private var lastAmount = 0L
    private var lastCurrency = "gbp"

    fun expect(amountMinor: Long, currency: String) {
        lastAmount = amountMinor
        lastCurrency = currency
    }

    /** The SDK reports the reader gone (reboot, nightly restart, handoff loss). */
    fun dropConnection() {
        connectedNow = false
        onDisconnect()
    }

    override fun init(): Boolean {
        if (initOk) initialised = true
        return initOk
    }

    override fun isInitialised() = initialised

    override fun isConnected() = connectedNow

    override fun discoverAndConnect(cb: (String?) -> Unit): Cancelable {
        connectCalls++
        if (!connectHang) {
            connectedNow = connectError == null
            cb(connectError)
        }
        return object : Cancelable {
            override fun cancel(done: () -> Unit) {
                connectCancels++
                done()
            }
        }
    }

    override fun setOnDisconnect(listener: () -> Unit) {
        onDisconnect = listener
    }

    override fun retrieve(clientSecret: String, cb: (RetrievedIntent) -> Unit) {
        retrieved += clientSecret
        if (retrieveFails) return cb(RetrievedIntent.Failed)
        cb(
            RetrievedIntent.Found(
                clientSecret.substringBefore("_secret_"),
                retrieveStatus,
                retrieveAmount ?: lastAmount,
                retrieveCurrency ?: lastCurrency,
                retrieveLatestCharge,
            ),
        )
    }

    override fun collect(intentId: String, cb: (CollectOutcome) -> Unit): Cancelable {
        collected += intentId
        collectCb = cb
        autoCollect?.let { cb(it) }
        return object : Cancelable {
            override fun cancel(done: () -> Unit) {
                collectCancels++
                done()
            }
        }
    }

    override fun confirm(intentId: String, cb: (ConfirmOutcome) -> Unit): Cancelable {
        confirmed += intentId
        confirmCb = cb
        autoConfirm?.let { cb(it) }
        return object : Cancelable {
            override fun cancel(done: () -> Unit) = done()
        }
    }

    override fun cancel(intentId: String, cb: (Boolean) -> Unit) {
        cancelled += intentId
        cb(cancelOk)
    }

    override fun disconnect() {
        disconnects++
        connectedNow = false
    }
}
