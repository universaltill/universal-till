package com.universaltill.pos

import android.app.Service
import android.content.Intent
import android.os.Binder
import android.os.Build
import android.os.IBinder
import androidx.core.app.NotificationChannelCompat
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.universaltill.pos.onreader.ReaderPolicy
import mobile.Mobile

/**
 * Runs the embedded till server (mobile.Mobile) as a genuine Android
 * foreground service (ADR-0023 §1's target packaging shape), not tied to
 * MainActivity's own lifecycle. This is the fix for the first working
 * prototype's real limitation: with Start/Stop called directly from
 * onCreate/onDestroy, a screen rotation (which by default destroys and
 * recreates the Activity) would kill and restart the whole server —
 * losing in-memory basket state and forcing a visible reload for no
 * reason a cashier would understand. A foreground service outlives
 * Activity recreation entirely; MainActivity just binds to whichever
 * instance is already running (or starts a new one if none is).
 */
class TillService : Service() {
    private val binder = LocalBinder()

    /** [MainActivity] reads [address]/[startError] after binding, and can
     * register a listener to be notified once Start finishes (it may
     * still be starting up at bind time). */
    inner class LocalBinder : Binder() {
        val service: TillService get() = this@TillService
    }

    @Volatile
    var address: String? = null
        private set

    @Volatile
    var startError: String? = null
        private set

    private val listeners = mutableListOf<(String?, String?) -> Unit>()

    /** ADR-0228 Decision 4: WakeLock + WifiLock held only while the LAN role is ON
     * (see [setLanMode]); the ut-docs#2722 MulticastLock is held for the service's life. */
    private lateinit var keepAwake: KeepAwakeController

    /** ADR-0229 Decision 3 shell; inert until Go pushes Mobile.tseShellWanted(). */
    private lateinit var tseShell: TseShellController

    /** Registers a listener for the (address, error) Start eventually
     * resolves to — called immediately with the current state if Start
     * has already finished (success or failure) by the time this is
     * called, so a late-binding Activity (e.g. after rotation) doesn't
     * miss an already-resolved result.
     *
     * Correctness note (confirmed by independent review, 2026-07-25 —
     * do not reorder these two operations): this registers under the
     * [listeners] lock, THEN reads [address]/[startError] outside it.
     * [onCreate]'s worker thread does the reverse — writes address/
     * startError, THEN snapshots [listeners] under the lock. Because both
     * sides use the same monitor, the two critical sections can never
     * overlap, which guarantees every listener is called at least once
     * (either by this immediate replay, or by the worker's later
     * snapshot) — flipping the order here would open a real window where
     * a listener registered between the worker's write and its lock
     * acquisition is never called at all. A listener CAN be called twice
     * in the current, safe ordering (harmless here — MainActivity's own
     * reload-avoidance check absorbs it); don't rely on exactly-once if
     * this mechanism is ever reused for something that isn't idempotent. */
    fun addListener(listener: (address: String?, error: String?) -> Unit) {
        synchronized(listeners) { listeners.add(listener) }
        if (address != null || startError != null) {
            listener(address, startError)
        }
    }

    fun removeListener(listener: (String?, String?) -> Unit) {
        synchronized(listeners) { listeners.remove(listener) }
    }

    override fun onBind(intent: Intent?): IBinder = binder

    // ut-docs#414 (independent review, 2026-08-07): a plain Service's own
    // getString() does NOT follow AppCompatDelegate.setApplicationLocales()
    // on API 24-32 — that per-app-language mechanism only patches
    // AppCompatActivity contexts on those levels (AppCompatDelegate's own
    // javadoc says so explicitly). ContextCompat.getString/getContextForLanguage
    // is the documented fix: it resolves against the process-wide per-app
    // locale AppCompatDelegate maintains, regardless of what kind of
    // Context asks. Every string this Service surfaces to a real user (the
    // notification title/text, the channel name) MUST go through this, not
    // the bare getString() the rest of this file used before that review.
    private fun str(resId: Int) = ContextCompat.getString(this, resId)

    override fun onCreate() {
        super.onCreate()
        val channel =
            NotificationChannelCompat.Builder(CHANNEL_ID, NotificationManagerCompat.IMPORTANCE_LOW)
                .setName(str(R.string.notification_channel_name))
                .build()
        NotificationManagerCompat.from(this).createNotificationChannel(channel)
        startForeground(NOTIFICATION_ID, buildNotification(str(R.string.status_starting)))
        // ut-docs#7093 / ADR-0235 D6: the reader manifest removes WAKE_LOCK / Wi-Fi / multicast permissions, so the
        // on-reader app gets inert locks (acquiring a real one without its permission throws SecurityException).
        keepAwake = if (ReaderPolicy.allowsWakeLock()) KeepAwake.controller(this) else KeepAwake.inertController()
        // The multicast lock follows the service (as before this branch) so a
        // satellite can still browse mDNS; wake/Wi-Fi locks wait for the LAN role.
        keepAwake.serviceStarted()
        tseShell = TseShellController(applicationContext)
        // Locks are NOT held until the owner's LAN setting says ON: whoever
        // owns that decision (the Go bridge) calls setLanMode(true) after start,
        // again after every service restart.

        startServer()
    }

    /** One start attempt in flight at a time (onCreate, or the on-reader error screen's Retry). */
    @Volatile
    private var starting = false

    /**
     * ut-docs#7093 / ADR-0235 D7: the on-reader app's start-failure screen has a Retry (boot must never be a dead end
     * on a device with no launcher of ours to fall back to). A no-op while a start runs or once the server is up.
     */
    fun retryStart() {
        if (address != null || starting) return
        startError = null
        updateNotification(str(R.string.status_starting))
        startServer()
    }

    private fun startServer() {
        starting = true
        // Start() is idempotent (mobile/mobile.go) — a service restart
        // (e.g. START_STICKY after the OS killed it under memory
        // pressure) safely re-attaches rather than double-starting.
        Thread {
            try {
                // ut-docs#1751 (ADR-0080): register Android's Bluetooth
                // stack BEFORE the server starts, so the very first request
                // after boot already has a backend. Until this call existed
                // the seam added by ut-docs#1721 had no implementation
                // behind it and every Android till failed closed with
                // "not supported on this platform" (ut-docs#1643).
                // Application Context, not this Service: the bridge outlives
                // any one component and needs no UI. Nothing here can throw
                // into the start path — the constructor only stores a
                // reference; the adapter is not touched until a request
                // arrives.
                // ut-docs#2235: register the device's hardware model BEFORE
                // the server starts, same reasoning as the Bluetooth bridge
                // just below — the very first diagnostics inventory event
                // this boot emits (internal/pages/diagnostics_settings.go's
                // emitDiagnosticsInventory) must already see it, not report
                // "" for the first event and the real value only from the
                // next boot on.
                Mobile.setDeviceModel(Build.MODEL)
                // ADR-0194 §2.3 (ut-docs#6388): the install channel is a build
                // constant, handed to Go once BEFORE start. It decides whether
                // plan purchase, claim link/QR and self-update exist.
                Mobile.setInstallChannel(BuildConfig.INSTALL_CHANNEL)
                // ut-docs#7093 / ADR-0235 D3: on the on-reader app Go must have resolved channel `reader`, or the
                // loopback force, the shell cookie and the LAN refusal would silently be off. Fail closed: the server
                // is never started and the error screen shows (MainActivity's listener).
                if (!ReaderPolicy.channelIsAcceptable(BuildConfig.ON_READER_APP, Mobile.reportedInstallChannel())) {
                    throw IllegalStateException(READER_CHANNEL_MISMATCH)
                }
                // ADR-0235 D6: no Bluetooth printer bridge, no keep-awake bridge and no TSE shell on the on-reader app.
                if (ReaderPolicy.registersBluetoothBridge()) Mobile.setBluetoothBridge(BluetoothBridgeImpl(applicationContext))
                // ADR-0228 Decision 4: Go pushes the LAN mode to this bridge after
                // every start and restart (in-process flips included).
                if (ReaderPolicy.registersKeepAwakeBridge()) Mobile.setKeepAwakeBridge(KeepAwakeBridgeImpl(this))
                // ADR-0229 Decision 3 (Proposed, flag OFF): nothing is registered
                // until Go says the shell is wanted (setting on, hardware provider,
                // driver in this build).
                if (ReaderPolicy.registersTseShell()) tseShell.start()
                val addr = Mobile.start(filesDir.absolutePath)
                address = addr
                // Start() is idempotent: a service restart while Go kept running
                // returns early without pushing, so ask Go for its answer here too.
                setLanMode(Mobile.lanServerOn())
                // ut-docs#412: the notification text never carries the raw
                // loopback address (real Android requirement to convey
                // "still running" — but not a place to leak an internal
                // bind detail to the end user). The listener callback still
                // gets the real addr — MainActivity's debug-only status bar
                // and the WebView's loadUrl() both need it.
                updateNotification(str(R.string.notification_running))
                synchronized(listeners) { listeners.toList() }.forEach { it(addr, null) }
            } catch (e: Exception) {
                val message = e.message ?: e.toString()
                startError = message
                updateNotification(String.format(str(R.string.status_failed), message))
                synchronized(listeners) { listeners.toList() }.forEach { it(null, message) }
            } finally {
                starting = false
            }
        }.start()
    }

    // ut-docs#414: called by MainActivity right after it applies a newly-
    // detected till locale, so the persistent notification (and the
    // channel name, which Android only re-reads when the SAME channel ID
    // is recreated with a new name — safe/idempotent, not a new channel)
    // catch up immediately instead of staying in the previous language
    // until this Service is next restarted. str() above already resolves
    // against the just-updated per-app locale by the time this runs.
    fun refreshLocalizedNotification() {
        val channel =
            NotificationChannelCompat.Builder(CHANNEL_ID, NotificationManagerCompat.IMPORTANCE_LOW)
                .setName(str(R.string.notification_channel_name))
                .build()
        NotificationManagerCompat.from(this).createNotificationChannel(channel)
        val text =
            when {
                address != null -> str(R.string.notification_running)
                startError != null -> String.format(str(R.string.status_failed), startError)
                else -> str(R.string.status_starting)
            }
        updateNotification(text)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int = START_STICKY

    override fun onDestroy() {
        super.onDestroy()
        // Detach the Go side FIRST: the start thread or a Go-side SyncLanMode
        // must not reach this destroyed service (it also pins it in memory).
        Mobile.setKeepAwakeBridge(null)
        if (::keepAwake.isInitialized) keepAwake.releaseAll()
        if (::tseShell.isInitialized) tseShell.stop()
        KeepAwake.lanModeOn = false
        // Mobile.stop() blocks until the server has fully torn down
        // (internal/app.Run's deferred database.Close() included) —
        // internal/server.Start alone allows up to a 5s graceful-shutdown
        // drain. A fully detached, un-joined thread (the first version of
        // this method) would race that whole drain against however long
        // Android gives the process after onDestroy() returns before
        // reclaiming it — routinely discarding a graceful-shutdown window
        // the OS explicitly granted, for an ordinary user-driven stop
        // (independent review, 2026-07-25). Joining with a bounded
        // timeout here — briefly blocking the main thread during
        // shutdown, not during normal operation — captures most of that
        // benefit without risking an indefinite hang if something's
        // genuinely stuck: this is a one-time-per-stop cost, not a
        // per-frame one, so it's an acceptable tradeoff a plain ANR
        // budget (several seconds) easily covers.
        val stopper = Thread { Mobile.stop() }
        stopper.start()
        stopper.join(STOP_JOIN_TIMEOUT_MS)
    }

    /**
     * ADR-0228 Decision 4 (ut-docs#7327): called when the LAN setting is (or
     * becomes) ON/OFF. ON acquires the partial WakeLock and the WifiLock and
     * makes the till window keep the screen on; OFF releases them. The
     * MulticastLock (ut-docs#2722) is held for the service's lifetime, ON or OFF.
     */
    fun setLanMode(on: Boolean) {
        // ADR-0235 D5: the on-reader app has no LAN role; setLanMode(true) is refused there.
        keepAwake.setLanMode(on && ReaderPolicy.allowsLanMode())
        // Read back: a destroyed service refuses the mode (never ON after onDestroy).
        KeepAwake.lanModeOn = keepAwake.lanModeOn
    }

    /** The "protected from sleep" state for the guidance card (ux.md). */
    fun sleepProtection(): SleepProtection.Result {
        val (charging, pct) = KeepAwake.battery(this)
        return SleepProtection.evaluate(
            SleepProtection.Snapshot(
                serviceRunning = address != null,
                wakeLockHeld = keepAwake.wakeLockHeld,
                wifiLockHeld = keepAwake.wifiLockHeld,
                multicastLockHeld = keepAwake.multicastLockHeld,
                charging = charging,
                batteryPercent = pct,
                batteryOptExempt = KeepAwake.isBatteryOptimisationExempt(this),
                screenStaysOn = keepAwake.lanModeOn,
            ),
            lanModeOn = keepAwake.lanModeOn,
        )
    }

    /** ADR-0228 diagnostics line (one, when ON): lock and battery-optimisation state. */
    fun diagnosticsLine(): String =
        "keepawake lan=${keepAwake.lanModeOn} wake=${keepAwake.wakeLockHeld} wifi=${keepAwake.wifiLockHeld} " +
            "mcast=${keepAwake.multicastLockHeld} battopt_exempt=${KeepAwake.isBatteryOptimisationExempt(this)}" +
            if (::tseShell.isInitialized) " | ${tseShell.diagnosticsLine()}" else ""

    private fun buildNotification(text: String) =
        NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle(str(R.string.app_name))
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_stat_till)
            .setOngoing(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()

    private fun updateNotification(text: String) {
        NotificationManagerCompat.from(this).notify(NOTIFICATION_ID, buildNotification(text))
    }

    companion object {
        private const val CHANNEL_ID = "till_service"
        private const val NOTIFICATION_ID = 1
        private const val STOP_JOIN_TIMEOUT_MS = 3000L

        /** The start error the on-reader app shows when Go did not resolve channel `reader` (ADR-0235 D3). */
        const val READER_CHANNEL_MISMATCH = "reader_channel_mismatch"
    }
}
