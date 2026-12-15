package com.universaltill.pos

import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.Uri
import android.net.wifi.WifiManager
import android.os.BatteryManager
import android.os.Build
import android.os.PowerManager
import android.provider.Settings

/**
 * ADR-0228 Decision 4 (ut-docs#7327): the Android side of keep-awake. State
 * and the lock lifecycle are in [SleepProtection]/[KeepAwakeController] (JVM
 * tested); this file only talks to the platform. Everything here is
 * best-effort and never blocks the till.
 */
object KeepAwake {
    /** Read by MainActivity so the screen never drops while the LAN role is ON. */
    @Volatile
    var lanModeOn: Boolean = false

    private const val WAKE_TAG = "unitill:main-till"
    private const val WIFI_TAG = "unitill-main-till"
    private const val MDNS_TAG = "unitill-mdns"

    @Suppress("DEPRECATION")
    fun controller(context: Context): KeepAwakeController {
        val app = context.applicationContext
        val pm = app.getSystemService(Context.POWER_SERVICE) as? PowerManager
        val wm = app.getSystemService(Context.WIFI_SERVICE) as? WifiManager
        val wake = pm?.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, WAKE_TAG)?.apply { setReferenceCounted(false) }
        // FULL_HIGH_PERF on every level (deprecated; replaced by low-latency from API 34).
        val wifi = wm?.createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, WIFI_TAG)?.apply { setReferenceCounted(false) }
        val mdns = wm?.createMulticastLock(MDNS_TAG)?.apply { setReferenceCounted(false) }
        return KeepAwakeController(wrap(wake), wrap(wifi), wrap(mdns))
    }

    /**
     * ut-docs#7093 / ADR-0235 D6: the on-reader app has no WAKE_LOCK / Wi-Fi / multicast permission, so its controller
     * holds no platform lock at all (never `newWakeLock`/`createWifiLock`; acquiring one would throw).
     */
    fun inertController(): KeepAwakeController {
        val none = object : KeepAwakeController.Lock {
            override val isHeld get() = false
            override fun acquire() {}
            override fun release() {}
        }
        return KeepAwakeController(none, none, none)
    }

    private fun wrap(l: PowerManager.WakeLock?) = object : KeepAwakeController.Lock {
        override val isHeld get() = l?.isHeld == true
        override fun acquire() { l?.acquire() }
        override fun release() { l?.release() }
    }

    private fun wrap(l: WifiManager.WifiLock?) = object : KeepAwakeController.Lock {
        override val isHeld get() = l?.isHeld == true
        override fun acquire() { l?.acquire() }
        override fun release() { l?.release() }
    }

    private fun wrap(l: WifiManager.MulticastLock?) = object : KeepAwakeController.Lock {
        override val isHeld get() = l?.isHeld == true
        override fun acquire() { l?.acquire() }
        override fun release() { l?.release() }
    }

    /** null = the platform would not say. */
    fun isBatteryOptimisationExempt(context: Context): Boolean? =
        try {
            (context.getSystemService(Context.POWER_SERVICE) as? PowerManager)
                ?.isIgnoringBatteryOptimizations(context.packageName)
        } catch (e: RuntimeException) {
            null
        }

    /** Whether this build's manifest declares the one-tap prompt permission (sideload / iMin only). */
    fun promptPermissionDeclared(context: Context): Boolean =
        try {
            @Suppress("DEPRECATION")
            val info = context.packageManager.getPackageInfo(context.packageName, android.content.pm.PackageManager.GET_PERMISSIONS)
            info.requestedPermissions?.contains(android.Manifest.permission.REQUEST_IGNORE_BATTERY_OPTIMIZATIONS) == true
        } catch (e: Exception) {
            false
        }

    /** The intent the "Open battery settings" / "Allow" button starts (ADR-0228: per flavour). */
    fun batteryIntent(context: Context): Intent =
        when (SleepProtection.batteryAction(promptPermissionDeclared(context))) {
            SleepProtection.BatteryAction.SYSTEM_PROMPT ->
                Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:${context.packageName}"))
            SleepProtection.BatteryAction.SETTINGS_SCREEN ->
                Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
        }.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)

    /** (charging, percent); either may be null when the platform gives nothing. */
    fun battery(context: Context): Pair<Boolean?, Int?> {
        val i = context.registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED)) ?: return null to null
        val status = i.getIntExtra(BatteryManager.EXTRA_STATUS, -1)
        val charging = if (status < 0) null else status == BatteryManager.BATTERY_STATUS_CHARGING || status == BatteryManager.BATTERY_STATUS_FULL
        val level = i.getIntExtra(BatteryManager.EXTRA_LEVEL, -1)
        val scale = i.getIntExtra(BatteryManager.EXTRA_SCALE, -1)
        val pct = if (level < 0 || scale <= 0) null else level * 100 / scale
        return charging to pct
    }

    @Suppress("unused")
    val sdkInt: Int get() = Build.VERSION.SDK_INT
}
