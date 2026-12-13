package com.universaltill.pos.onreader

import com.universaltill.pos.BuildConfig

/**
 * ut-docs#7093 / ADR-0235 D6: the ONE place that says which permission-backed (or reader-incompatible) features are
 * off on the on-reader app. The reader manifest removes WAKE_LOCK, ACCESS_WIFI_STATE, CHANGE_WIFI_MULTICAST_STATE,
 * MODIFY_AUDIO_SETTINGS, CAMERA, RECORD_AUDIO and POST_NOTIFICATIONS, and calling a protected API without its
 * permission throws SecurityException, so every call site asks this object first. Pure: [on] is the only input, so a
 * JVM test pins every guard for both values.
 *
 * Nothing here has run on a real S710 (blocked:env, android/README.md "On-reader app").
 */
object ReaderPolicy {
    /** The build constant, never a runtime setting. */
    val onReaderApp: Boolean get() = BuildConfig.ON_READER_APP

    fun allowsWakeLock(on: Boolean = onReaderApp) = !on
    fun allowsWifiLock(on: Boolean = onReaderApp) = !on
    fun allowsMulticastLock(on: Boolean = onReaderApp) = !on

    /** The LAN role: never on a reader (loopback only, ADR-0235 D5); `setLanMode(true)` is refused. */
    fun allowsLanMode(on: Boolean = onReaderApp) = !on

    /** The S710 has no gallery: its GET_CONTENT picker opens a documents screen that never returns to the app. */
    fun allowsFilePicker(on: Boolean = onReaderApp) = !on
    /**
     * The camera reads barcodes on the reader (ADR-0235 amendment, owner 2026-12-09): CAMERA is on Stripe's
     * allowlist and the sell screen's scanner decodes locally. The microphone stays off.
     */
    @Suppress("UNUSED_PARAMETER")
    fun allowsCamera(on: Boolean = onReaderApp) = true
    fun allowsMicrophone(on: Boolean = onReaderApp) = !on
    fun allowsNotificationPermissionRequest(on: Boolean = onReaderApp) = !on

    /** Screen pinning / Device Owner / lock task: the OS is the kiosk; pinning could trap the handoff (D7). */
    fun allowsKioskLock(on: Boolean = onReaderApp) = !on
    fun registersKioskBridge(on: Boolean = onReaderApp) = !on
    fun registersTseShell(on: Boolean = onReaderApp) = !on
    fun registersBluetoothBridge(on: Boolean = onReaderApp) = !on
    fun registersKeepAwakeBridge(on: Boolean = onReaderApp) = !on

    /** The Activity may keep the screen on while a sale is open (a window flag, no permission). */
    fun keepsScreenOnWhileSaleOpen(on: Boolean = onReaderApp) = on

    /** On a reader the Go server must report channel `reader`, else the start is refused (D3 fail-closed interaction). */
    fun channelIsAcceptable(onReaderApp: Boolean, goChannel: String): Boolean = !onReaderApp || goChannel == CHANNEL

    /**
     * The WebView's native BarcodeDetector needs Google Play services, which the S710 lacks: merely binding it throws
     * GooglePlayServicesMissingManifestValueException in the GPU process and kills the whole app (2026-12-13 field
     * report). So a reader page never sees the API; the bundled ZXing decoder scans.
     */
    fun removesNativeBarcodeDetector(on: Boolean = onReaderApp) = on

    /** Injected at document start (and again on page start as a fallback). Idempotent; the page treats undefined as unsupported. */
    const val REMOVE_NATIVE_BARCODE_DETECTOR_JS =
        "try{delete window.BarcodeDetector;}catch(e){}" +
            "if(typeof window.BarcodeDetector!=='undefined'){try{Object.defineProperty(window,'BarcodeDetector'," +
            "{value:undefined,configurable:true,writable:true});}catch(e){}}"

    const val CHANNEL = "reader"
}
