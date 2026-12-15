package com.universaltill.pos.onreader

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import com.universaltill.pos.BuildConfig
import com.universaltill.pos.tap.DeviceFacts
import com.universaltill.pos.tap.DeviceProbe

/**
 * ut-docs#7093 / ADR-0235 D7: device facts for the on-reader app. Ready = SDK initialised + Android >= 29 + online; NOT
 * "connected" (the engine connects lazily, else one onDisconnect would remove card payment until reboot). The phone
 * facts (NFC, GMS, arm, patch age...) are not consulted: [DeviceFacts.onReader] skips them, so they are reported as the
 * neutral value here and never read. Reads only ConnectivityManager (ACCESS_NETWORK_STATE, already allowlisted).
 */
class ReaderDeviceProbe(context: Context, private val sdkInitialised: () -> Boolean) : DeviceProbe {
    private val ctx = context.applicationContext

    override fun facts(): DeviceFacts {
        val cm = ctx.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        val caps = cm.activeNetwork?.let { cm.getNetworkCapabilities(it) }
        val online =
            caps?.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) == true &&
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
        return readerFacts(BuildConfig.ON_READER_APP, sdkInitialised(), Build.VERSION.SDK_INT, online)
    }

    companion object {
        /** Pure so the mapping is JVM-testable. */
        fun readerFacts(flagOn: Boolean, sdkPresent: Boolean, sdkInt: Int, online: Boolean) =
            DeviceFacts(
                flagOn = flagOn, sdkPresent = sdkPresent, sdkInt = sdkInt, abiOk = true, hasNfc = true, nfcEnabled = true,
                hasGms = true, hasPlayStore = true, keystoreVersion = 0, securityPatchEpochDay = null, nowEpochDay = 0,
                devOptionsOn = false, debuggable = false, locationPermission = true, locationServicesOn = true,
                online = online, educationAccepted = true, onReader = true,
            )
    }
}
