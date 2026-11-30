package com.universaltill.pos

/**
 * ADR-0228 Decision 4 (keep-awake), pure part: the "protected from sleep"
 * status the guidance card shows (ux.md), plus the small decisions the Android
 * glue needs. No Android types, so it runs on the JVM. Nothing here is a
 * compliance claim, and "Protected" only means the things the app can read are
 * in place: the device gates of ADR-0228 Decision 7 decide whether a tablet
 * really stays reachable.
 */
object SleepProtection {
    enum class Status { NOT_APPLICABLE, PROTECTED, PARTIAL, UNKNOWN }

    enum class RowState { DONE, NEEDS_ACTION, CANNOT_CHECK }

    enum class Row { LOCKS, CHARGER, BATTERY_OPTIMISATION, SCREEN, WIFI_LOCK }

    enum class WifiLockKind { FULL_HIGH_PERF }

    enum class BatteryAction { SYSTEM_PROMPT, SETTINGS_SCREEN }

    /** null = the platform would not tell us (vendor lock-down); never guessed. */
    data class Snapshot(
        val serviceRunning: Boolean,
        val wakeLockHeld: Boolean,
        val wifiLockHeld: Boolean,
        val multicastLockHeld: Boolean,
        val charging: Boolean?,
        val batteryPercent: Int?,
        val batteryOptExempt: Boolean?,
        /** The till window keeps the screen on (the screen-awake setting is forced to never drop while ON). */
        val screenStaysOn: Boolean,
    )

    data class Result(val status: Status, val rows: Map<Row, RowState>, val needsAction: Int)

    const val LOW_BATTERY_PERCENT = 30

    fun evaluate(s: Snapshot, lanModeOn: Boolean = true): Result {
        if (!lanModeOn) return Result(Status.NOT_APPLICABLE, emptyMap(), 0)
        fun ok(b: Boolean) = if (b) RowState.DONE else RowState.NEEDS_ACTION
        fun tri(b: Boolean?) = when (b) {
            null -> RowState.CANNOT_CHECK
            true -> RowState.DONE
            false -> RowState.NEEDS_ACTION
        }
        val charger = when {
            s.charging == null -> RowState.CANNOT_CHECK
            s.charging -> RowState.DONE
            s.batteryPercent != null && s.batteryPercent < LOW_BATTERY_PERCENT -> RowState.NEEDS_ACTION
            s.batteryPercent == null -> RowState.CANNOT_CHECK
            else -> RowState.DONE
        }
        // The multicast lock is deliberately not a row: its denial never blocks pairing.
        val rows = linkedMapOf(
            Row.LOCKS to ok(s.serviceRunning && s.wakeLockHeld),
            Row.CHARGER to charger,
            Row.BATTERY_OPTIMISATION to tri(s.batteryOptExempt),
            Row.SCREEN to ok(s.screenStaysOn),
            Row.WIFI_LOCK to ok(s.wifiLockHeld),
        )
        val needs = rows.values.count { it == RowState.NEEDS_ACTION }
        val status = when {
            needs > 0 -> Status.PARTIAL
            rows.values.any { it == RowState.CANNOT_CHECK } -> Status.UNKNOWN
            else -> Status.PROTECTED
        }
        return Result(status, rows, needs)
    }

    /**
     * Request the high-performance lock on every API level. From API 34 the
     * platform replaces it with the low-latency lock, which holds only with the
     * screen on and the app in front (ADR-0228 Decision 4, [U]).
     */
    fun wifiLockKind(@Suppress("UNUSED_PARAMETER") sdkInt: Int): WifiLockKind = WifiLockKind.FULL_HIGH_PERF

    /** Whether any Wi-Fi lock is documented to hold with the screen off. False from 34: the screen must stay on. */
    fun screenOffWifiDocumented(sdkInt: Int): Boolean = sdkInt < 34

    /**
     * Only a build whose manifest declares REQUEST_IGNORE_BATTERY_OPTIMIZATIONS
     * (the sideload / iMin flavours) may fire the one-tap system prompt; the
     * Play manifest removes it and check-aab.sh fails a bundle that carries it.
     */
    fun batteryAction(permissionDeclared: Boolean): BatteryAction =
        if (permissionDeclared) BatteryAction.SYSTEM_PROMPT else BatteryAction.SETTINGS_SCREEN
}

/**
 * Holds the locks (ADR-0228 Decision 4, amended 2026-11-29). The MulticastLock
 * is held whenever the service runs, as before this branch: a satellite or an
 * additional till is OFF by design and is the one that BROWSES mDNS to find its
 * main, and a Wi-Fi driver that filters multicast would otherwise never deliver
 * the answers. The partial WakeLock and the WifiLock are held only while the
 * LAN role is ON ("a non-main tablet pays no battery for a role it does not
 * have"). The locks are injected so the lifecycle is tested without Android. A
 * denied lock is reported as not held and never stops the others. After
 * [releaseAll] (onDestroy) nothing is ever acquired again, so a late call from
 * the start thread or from Go cannot take a lock on a dead service.
 */
class KeepAwakeController(
    private val wakeLock: Lock,
    private val wifiLock: Lock,
    private val multicastLock: Lock,
) {
    interface Lock {
        val isHeld: Boolean
        /** May throw RuntimeException when the platform denies it. */
        fun acquire()
        fun release()
    }

    @Volatile
    var lanModeOn: Boolean = false
        private set

    @Volatile
    private var destroyed = false

    val wakeLockHeld get() = wakeLock.isHeld
    val wifiLockHeld get() = wifiLock.isHeld
    val multicastLockHeld get() = multicastLock.isHeld

    /** onCreate: the multicast lock follows the service, not the LAN role. */
    @Synchronized
    fun serviceStarted() {
        if (destroyed) return
        acquireBestEffort(multicastLock)
    }

    @Synchronized
    fun setLanMode(on: Boolean) {
        if (destroyed) return
        lanModeOn = on
        if (on) {
            acquireBestEffort(wakeLock)
            acquireBestEffort(wifiLock)
        } else {
            releaseBestEffort(wakeLock)
            releaseBestEffort(wifiLock)
        }
    }

    /** onDestroy: all three, whatever the mode, and no acquisition afterwards. */
    @Synchronized
    fun releaseAll() {
        destroyed = true
        lanModeOn = false
        for (l in listOf(wakeLock, wifiLock, multicastLock)) releaseBestEffort(l)
    }

    private fun acquireBestEffort(l: Lock) {
        if (!l.isHeld) try { l.acquire() } catch (_: RuntimeException) { /* best effort */ }
    }

    private fun releaseBestEffort(l: Lock) {
        try { if (l.isHeld) l.release() } catch (_: RuntimeException) { }
    }
}
