package com.universaltill.pos.onreader

import android.content.Context
import com.stripe.stripeterminal.Terminal
import com.stripe.stripeterminal.external.callable.AppsOnDevicesListener
import com.stripe.stripeterminal.external.callable.Callback
import com.stripe.stripeterminal.external.callable.ConnectionTokenCallback
import com.stripe.stripeterminal.external.callable.ConnectionTokenProvider
import com.stripe.stripeterminal.external.callable.DiscoveryListener
import com.stripe.stripeterminal.external.callable.OfflineListener
import com.stripe.stripeterminal.external.callable.PaymentIntentCallback
import com.stripe.stripeterminal.external.callable.ReaderCallback
import com.stripe.stripeterminal.external.callable.TerminalListener
import com.stripe.stripeterminal.external.models.ConnectionConfiguration
import com.stripe.stripeterminal.external.models.ConnectionTokenException
import com.stripe.stripeterminal.external.models.DiscoveryConfiguration
import com.stripe.stripeterminal.external.models.DisconnectReason
import com.stripe.stripeterminal.external.models.LocaleConfig
import com.stripe.stripeterminal.external.models.OfflineStatus
import com.stripe.stripeterminal.external.models.PaymentIntent
import com.stripe.stripeterminal.external.models.PaymentIntentStatus
import com.stripe.stripeterminal.external.models.TerminalException
import com.stripe.stripeterminal.log.LogLevel
import com.universaltill.pos.BuildConfig
import com.universaltill.pos.tap.Cancelable
import com.universaltill.pos.tap.CloudApi
import com.universaltill.pos.tap.CloudException
import com.universaltill.pos.tap.CollectOutcome
import com.universaltill.pos.tap.ConfirmOutcome
import com.universaltill.pos.tap.CancelKind
import com.universaltill.pos.tap.IntentStatus
import com.universaltill.pos.tap.StripeErrorMapper
import com.universaltill.pos.tap.UTReaderLine
import com.universaltill.pos.tap.parseConnectionToken
import java.util.concurrent.Executors

/**
 * The ONLY file that imports the Stripe Terminal SDK on the on-reader app (ut-docs#7093 / ADR-0235 D4). Thin: no
 * decisions live here (all of them are in AppsOnDevicesReader / TapToPayEngine / IntentDecision). The connection
 * token comes from the cloud broker per request, fresh and never cached or logged; there is NO Stripe secret key on the
 * device. Callbacks are delivered on the SDK's thread; [AppsOnDevicesReader] hops to main. Not JVM-testable (it needs the
 * SDK and the S710): blocked:env, the DevKit checklist covers it. No card data is read: ids, status, decline code only.
 */
class StripeAppsOnDevicesClient(
    private val appContext: Context,
    private val cloud: CloudApi,
    /** One UTReader line per SDK failure (see [describe]); never a secret, token or card data. */
    private val log: (String) -> Unit = {},
) : AppsOnDevicesClient {
    private val io = Executors.newSingleThreadExecutor()
    private val intents = java.util.concurrent.ConcurrentHashMap<String, PaymentIntent>()
    @Volatile private var onDisconnect: () -> Unit = {}

    override fun isInitialised(): Boolean = Terminal.isInitialized()

    override fun init(): Boolean {
        if (Terminal.isInitialized()) return true
        return try {
            Terminal.init(
                appContext,
                if (BuildConfig.DEBUG) LogLevel.WARNING else LogLevel.ERROR,
                object : ConnectionTokenProvider {
                    override fun fetchConnectionToken(callback: ConnectionTokenCallback) {
                        // ALWAYS answered, whatever goes wrong (an unanswered callback hangs the SDK); off the SDK thread.
                        io.execute {
                            try {
                                callback.onSuccess(parseConnectionToken(cloud.connectionToken()))
                            } catch (e: Throwable) {
                                callback.onFailure(ConnectionTokenException(if (e is CloudException) e.code else "cloud_error"))
                            }
                        }
                    }
                },
                object : TerminalListener {},
                object : OfflineListener {
                    override fun onOfflineStatusChange(offlineStatus: OfflineStatus) {}

                    override fun onPaymentIntentForwarded(paymentIntent: PaymentIntent, e: TerminalException?) {}

                    override fun onForwardingFailure(e: TerminalException) {}
                },
                LocaleConfig.CardLanguagePreferenceIfAvailable,
            )
            true
        } catch (_: Throwable) {
            false
        }
    }

    override fun isConnected(): Boolean = Terminal.isInitialized() && Terminal.getInstance().connectedReader != null

    override fun setOnDisconnect(listener: () -> Unit) {
        onDisconnect = listener
    }

    /**
     * The whole SDK failure in one line: step, exception class, error code, message and the API error (code and
     * message) if Stripe sent one. Apps on Devices takes no location in its connect configuration: the reader
     * connects with the location it is registered at, and the connection token (minted by the cloud, scoped to one
     * location) must be for that same location, so the line says so instead of a made-up id.
     */
    private fun describe(step: String, e: TerminalException): String =
        UTReaderLine.of(step, e.javaClass.simpleName, e.errorCode.name, e.errorMessage, e.apiError?.code, e.apiError?.message)

    override fun discoverAndConnect(cb: (String?) -> Unit): Cancelable {
        val t = try { Terminal.getInstance() } catch (_: Throwable) { cb("reader_error"); return NONE }
        var discovery: com.stripe.stripeterminal.external.callable.Cancelable? = null
        var connecting = false
        var finished = false
        fun end(err: String?) {
            if (finished) return
            finished = true
            cb(err)
        }
        discovery =
            t.discoverReaders(
                DiscoveryConfiguration.AppsOnDevicesDiscoveryConfiguration(),
                object : DiscoveryListener {
                    override fun onUpdateDiscoveredReaders(readers: List<com.stripe.stripeterminal.external.models.Reader>) {
                        val r = readers.firstOrNull()
                        if (r == null || connecting || finished) return
                        connecting = true
                        t.connectReader(
                            r,
                            ConnectionConfiguration.AppsOnDevicesConnectionConfiguration(
                                object : AppsOnDevicesListener {
                                    override fun onDisconnect(reason: DisconnectReason) {
                                        onDisconnect()
                                    }
                                },
                            ),
                            object : ReaderCallback {
                                override fun onSuccess(reader: com.stripe.stripeterminal.external.models.Reader) = end(null)

                                override fun onFailure(e: TerminalException) {
                                    log(describe("connect", e))
                                    end(e.errorCode.name)
                                }
                            },
                        )
                    }
                },
                object : Callback {
                    // Discovery ended with no reader chosen: nothing left to wait for.
                    override fun onSuccess() {
                        if (!connecting) {
                            log("discover: ended with no reader (this device is not offered as a reader of the token's location)")
                            end("reader_error")
                        }
                    }

                    override fun onFailure(e: TerminalException) {
                        log(describe("discover", e))
                        if (!connecting) end(e.errorCode.name)
                    }
                },
            )
        return object : Cancelable {
            override fun cancel(done: () -> Unit) {
                val d = discovery
                if (d == null || d.isCompleted) return done()
                d.cancel(
                    object : Callback {
                        override fun onSuccess() = done()

                        override fun onFailure(e: TerminalException) = done()
                    },
                )
            }
        }
    }

    override fun retrieve(clientSecret: String, cb: (RetrievedIntent) -> Unit) {
        val t = try { Terminal.getInstance() } catch (_: Throwable) { return cb(RetrievedIntent.Failed) }
        t.retrievePaymentIntent(
            clientSecret,
            object : PaymentIntentCallback {
                override fun onSuccess(paymentIntent: PaymentIntent) {
                    paymentIntent.id?.let { intents[it] = paymentIntent }
                    cb(
                        RetrievedIntent.Found(
                            paymentIntent.id,
                            when (paymentIntent.status) {
                                PaymentIntentStatus.REQUIRES_PAYMENT_METHOD -> IntentStatus.REQUIRES_PAYMENT_METHOD
                                PaymentIntentStatus.CANCELED -> IntentStatus.CANCELED
                                PaymentIntentStatus.SUCCEEDED -> IntentStatus.SUCCEEDED
                                else -> IntentStatus.OTHER
                            },
                            paymentIntent.amount,
                            // A missing currency never equals the sale's: the decision table refuses / reports unknown.
                            paymentIntent.currency ?: "",
                            paymentIntent.latestChargeId,
                        ),
                    )
                }

                override fun onFailure(e: TerminalException) = cb(RetrievedIntent.Failed)
            },
        )
    }

    private fun wrap(c: com.stripe.stripeterminal.external.callable.Cancelable) =
        object : Cancelable {
            override fun cancel(done: () -> Unit) {
                if (c.isCompleted) return done()
                c.cancel(
                    object : Callback {
                        override fun onSuccess() = done()

                        override fun onFailure(e: TerminalException) = done()
                    },
                )
            }
        }

    override fun collect(intentId: String, cb: (CollectOutcome) -> Unit): Cancelable {
        val pi = intents[intentId] ?: run {
            cb(CollectOutcome.Failed("reader_error"))
            return NONE
        }
        // collectPaymentMethod ONLY (never processPaymentIntent / a combined call): the engine's "died before confirm
        // means nothing was charged" rule depends on collect and confirm being separate (ADR-0235 D7).
        return wrap(
            Terminal.getInstance().collectPaymentMethod(
                pi,
                object : PaymentIntentCallback {
                    override fun onSuccess(paymentIntent: PaymentIntent) {
                        intents[intentId] = paymentIntent
                        cb(CollectOutcome.Collected)
                    }

                    override fun onFailure(e: TerminalException) {
                        e.paymentIntent?.let { intents[intentId] = it }
                        val name = e.errorCode.name
                        cb(
                            when (StripeErrorMapper.cancelKind(name)) {
                                CancelKind.CUSTOMER -> CollectOutcome.Cancelled(true)
                                CancelKind.OPERATOR -> CollectOutcome.Cancelled(false)
                                CancelKind.NONE -> CollectOutcome.Failed(OnReaderErrors.collectReason(name))
                            },
                        )
                    }
                },
            ),
        )
    }

    override fun confirm(intentId: String, cb: (ConfirmOutcome) -> Unit): Cancelable {
        val pi = intents[intentId] ?: run {
            cb(ConfirmOutcome.Failed("reader_error"))
            return NONE
        }
        return wrap(
            Terminal.getInstance().confirmPaymentIntent(
                pi,
                object : PaymentIntentCallback {
                    override fun onSuccess(paymentIntent: PaymentIntent) {
                        intents[intentId] = paymentIntent
                        cb(
                            if (paymentIntent.status == PaymentIntentStatus.SUCCEEDED) {
                                ConfirmOutcome.Succeeded(paymentIntent.latestChargeId, null, null)
                            } else {
                                ConfirmOutcome.Failed("reader_error")
                            },
                        )
                    }

                    override fun onFailure(e: TerminalException) {
                        val decline = e.apiError?.declineCode
                        val status = e.paymentIntent?.status?.name
                        e.paymentIntent?.let { intents[intentId] = it }
                        cb(
                            if (StripeErrorMapper.isDecline(status, decline)) {
                                ConfirmOutcome.Declined(decline)
                            } else {
                                ConfirmOutcome.Failed(StripeErrorMapper.reason(e.errorCode.name))
                            },
                        )
                    }
                },
            ),
        )
    }

    override fun cancel(intentId: String, cb: (Boolean) -> Unit) {
        val pi = intents[intentId] ?: return cb(false)
        Terminal.getInstance().cancelPaymentIntent(
            pi,
            object : PaymentIntentCallback {
                override fun onSuccess(paymentIntent: PaymentIntent) {
                    intents.remove(intentId)
                    cb(true)
                }

                override fun onFailure(e: TerminalException) = cb(false)
            },
        )
    }

    override fun disconnect() {
        if (isConnected()) {
            Terminal.getInstance().disconnectReader(
                object : Callback {
                    override fun onSuccess() {}

                    override fun onFailure(e: TerminalException) {}
                },
            )
        }
    }

    private companion object {
        val NONE =
            object : Cancelable {
                override fun cancel(done: () -> Unit) = done()
            }
    }
}
