package com.universaltill.pos.onreader

import android.content.Context
import android.os.Build
import com.universaltill.pos.tap.CloudApi
import com.universaltill.pos.tap.MainScheduler
import com.universaltill.pos.tap.PrefsDoneStore
import com.universaltill.pos.tap.PrefsPendingStore
import com.universaltill.pos.tap.TapPrefs
import com.universaltill.pos.tap.TapToPayEngine
import com.universaltill.pos.tap.UiActions

/** The real side (ut-docs#7093 / ADR-0235): the `reader` flavor only. Needs a real S710 to be proven: blocked:env. */
object ReaderPlatform {
    const val sdkCompiledIn = true

    fun create(appContext: Context, ui: UiActions, cloud: CloudApi): TapToPayEngine? {
        // The reader runs on Android 10+ only (minSdk 29); below that no SDK class is touched.
        if (Build.VERSION.SDK_INT < ReaderBuild.MIN_SDK) return null
        val prefs = TapPrefs(appContext)
        val client = StripeAppsOnDevicesClient(appContext, cloud, log = { android.util.Log.w("UTReader", it) })
        val reader = AppsOnDevicesReader(client, cloud, MainScheduler(), OnReaderThreads.mainPoster(), OnReaderThreads.io(),
            log = { android.util.Log.w("UTReader", it) })
        // Init on the calling (main) thread now; a failure leaves it uninitialised and readiness reports sdk_missing.
        client.init()
        val probe = ReaderDeviceProbe(appContext) { client.isInitialised() }
        return TapToPayEngine(probe, reader, MainScheduler(), PrefsPendingStore(prefs), PrefsDoneStore(prefs), ui)
    }
}

object ReaderBuild {
    const val MIN_SDK = 29
}
