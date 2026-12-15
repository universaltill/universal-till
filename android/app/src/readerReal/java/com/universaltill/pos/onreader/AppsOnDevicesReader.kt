package com.universaltill.pos.onreader

import com.universaltill.pos.tap.Cancelable
import com.universaltill.pos.tap.CloudApi
import com.universaltill.pos.tap.CloudErrors
import com.universaltill.pos.tap.CloudException
import com.universaltill.pos.tap.CollectOutcome
import com.universaltill.pos.tap.ConfirmOutcome
import com.universaltill.pos.tap.ConnectAttempt
import com.universaltill.pos.tap.DetailCode
import com.universaltill.pos.tap.FlightGate
import com.universaltill.pos.tap.IntentDecision
import com.universaltill.pos.tap.IntentResult
import com.universaltill.pos.tap.Reader
import com.universaltill.pos.tap.Scheduler
import com.universaltill.pos.tap.StripeErrorMapper
import com.universaltill.pos.tap.parseSession
import java.util.concurrent.Executor

/**
 * ut-docs#7093 / ADR-0235 D4 + D7: the [Reader] of the on-reader app, over the [AppsOnDevicesClient] seam. No SDK
 * import (the only file that has one is StripeAppsOnDevicesClient), so the JVM tests drive it with FakeAppsOnDevices.
 * No payment decisions live here: the retrieve table is [IntentDecision] (shared with the phone adapter), every other
 * rule is TapToPayFlow/TapToPayEngine. Everything it reports is delivered through [main], so the flow stays
 * single-threaded; [io] runs the blocking cloud call.
 *
 * [handsOffUi] = true: the Stripe Reader app takes the screen during collect, so the engine keeps the bridge and the
 * foreground gate for a live flow (D7 rules 1-5). Readiness is NOT "connected" (D7): the connection is made lazily on
 * the first payment and again after any disconnect (reboot, nightly restart), never cached as a capability.
 */
class AppsOnDevicesReader(
    private val client: AppsOnDevicesClient,
    private val cloud: CloudApi,
    private val scheduler: Scheduler,
    private val main: MainPoster,
    private val io: Executor,
    private val connectTimeoutMs: Long = ConnectAttempt.TIMEOUT_MS,
    /** One line per connect failure, carrying the SDK error code (code-shaped only; never a message or a token). */
    private val log: (String) -> Unit = {},
) : Reader {
    @Volatile private var connectDetail: String? = null

    override val lastConnectDetail: String? get() = connectDetail

    override val handsOffUi: Boolean get() = true

    /** Main thread only. Cleared by the SDK's disconnect callback; re-checked against the SDK on every use. */
    private var connected = false
    private val gate = FlightGate()

    init {
        client.setOnDisconnect { main.post { connected = false } }
    }

    override fun ensureConnected(cb: (String?) -> Unit) {
        main.post {
            if (connected && client.isConnected()) return@post cb(null)
            connected = false
            // prepare and start may both ask: ONE connect runs, every caller gets its answer.
            if (!gate.join(cb)) return@post
            if (!client.isInitialised() && !client.init()) return@post gate.finish("not_ready")
            var handle: Cancelable? = null
            val attempt =
                ConnectAttempt(scheduler, connectTimeoutMs, abort = { handle?.cancel {} }) { err ->
                    connected = err == null
                    connectDetail = err?.let { DetailCode.stripe(it) }
                    if (err != null) log("reader connect failed: ${DetailCode.shaped(err) ?: "unreadable"}")
                    gate.finish(err?.let { connectError(it) })
                }
            handle = client.discoverAndConnect { err -> main.post { attempt.end(err) } }
        }
    }

    /**
     * SDK connect error names -> the engine's start-error vocabulary. Nothing exists yet and nothing was charged,
     * but the cashier is told WHY: no reader found at all ("reader_not_found": discovery ended or timed out empty)
     * is not the same as a reader that was found and refused the connection ("reader_connect_failed"). The raw SDK
     * code goes to the log line and to the setup detail, never into a payment verdict.
     */
    private fun connectError(err: String): String =
        when (err) {
            "not_ready", "offline", "connect_incomplete" -> err
            "reader_error" -> "reader_not_found"
            // Reader owned by another session/app: the same word the collect step uses.
            "READER_BUSY", "READER_CONNECTED_TO_ANOTHER_DEVICE", "CONNECT_FAILED_READER_IS_IN_USE" -> "reader_busy"
            // This SDK / reader software is not usable on this device: not a connection problem to retry.
            "UNSUPPORTED_SDK", "UNSUPPORTED_READER_VERSION", "FEATURE_NOT_ENABLED_ON_ACCOUNT" -> "reader_unsupported"
            // The SDK could not get a token from the cloud (role not confirmed, key, location): a set-up fault.
            "CONNECTION_TOKEN_PROVIDER_ERROR", "CONNECTION_TOKEN_PROVIDER_TIMED_OUT", "AUTHENTICATION_ERROR" -> "connection_token_failed"
            else -> if (StripeErrorMapper.reason(err) == "network") "offline" else "reader_connect_failed"
        }

    /** The cloud creates the PaymentIntent (direct charge, metadata, no fee); the reader only reads it back to collect. */
    override fun createIntent(amountMinor: Long, currency: String, key: String, cb: (IntentResult) -> Unit) {
        io.execute {
            val session =
                try {
                    parseSession(cloud.sessionCreate(amountMinor, currency, key))
                } catch (e: Throwable) {
                    val code = if (e is CloudException) e.code else "cloud_error"
                    return@execute main.post { cb(IntentResult.Failed(CloudErrors.toStartError(code))) }
                }
            main.post {
                // The intent id is the client secret's prefix: known even when the read-back fails.
                val knownId = session.clientSecret.substringBefore("_secret_")
                client.retrieve(session.clientSecret) { r ->
                    main.post {
                        cb(
                            when (r) {
                                is RetrievedIntent.Found ->
                                    IntentDecision.fromRetrieved(
                                        knownId, r.id, r.status, r.amountMinor, r.currency, r.latestChargeId,
                                        session, amountMinor, currency,
                                    )
                                RetrievedIntent.Failed -> IntentDecision.readFailed(knownId)
                            },
                        )
                    }
                }
            }
        }
    }

    /** Wraps an SDK-side cancel so its completion also lands on [main]. */
    private fun onMain(c: Cancelable) =
        object : Cancelable {
            override fun cancel(done: () -> Unit) = c.cancel { main.post(done) }
        }

    override fun collect(intentId: String, cb: (CollectOutcome) -> Unit): Cancelable =
        onMain(client.collect(intentId) { o -> main.post { cb(o) } })

    override fun confirm(intentId: String, cb: (ConfirmOutcome) -> Unit): Cancelable =
        onMain(client.confirm(intentId) { o -> main.post { cb(o) } })

    override fun cancelIntent(intentId: String, cb: (Boolean) -> Unit) {
        main.post { client.cancel(intentId) { ok -> main.post { cb(ok) } } }
    }

    override fun disconnect() {
        main.post {
            connected = false
            client.disconnect()
        }
    }
}
