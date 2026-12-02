package com.universaltill.pos

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Environment
import android.os.storage.StorageManager
import androidx.core.content.ContextCompat
import java.util.concurrent.Executors
import mobile.Mobile
import mobile.TseShellBridge
import mobile.TseVolumeBridge
import mobile.TseWantedListener

/**
 * ADR-0229 Decision 3 (still Proposed; ships dark, ut-docs#7327): the thin
 * Kotlin shell for a TSE card on removable storage. It resolves the
 * app-specific directory on the removable volume and forwards attach/detach
 * events to Go; it contains no signing logic, never reads or writes the card,
 * requests no storage permission (never MANAGE_EXTERNAL_STORAGE) and does not
 * open the USB device.
 *
 * Off by default: Go decides at runtime ([Mobile.tseShellWanted]: setting on,
 * provider is the hardware card, this build has a driver); until it says so
 * nothing is registered and no lock is held. Nothing says it works: the iMin
 * port and Android 11+ O_DIRECT behaviour are unverified.
 */
object TseShell {
    /** Go's runtime wish; false until Go pushes true. */
    fun wanted(): Boolean = Mobile.tseShellWanted()
}

/** What the shell tells Go; the Mobile-backed one is below, a fake in tests. */
interface TseNative {
    fun volumeChanged()
    fun cardRemoved()
}

class MobileTseNative : TseNative {
    // Go may wait on the driver's lock while an I/O is in flight: never on the main thread.
    private val io = Executors.newSingleThreadExecutor { r -> Thread(r, "tse-shell").apply { isDaemon = true } }
    override fun volumeChanged() { io.execute { Mobile.tseVolumeChanged() } }
    override fun cardRemoved() { io.execute { Mobile.tseCardRemoved() } }
}

class TseShellController(
    private val context: Context,
    private val native: TseNative = MobileTseNative(),
    private val choice: TseChoiceStore = PrefsTseChoiceStore(context),
    private val wakeLock: TseWakeLock = TseWakeLock(context),
) {
    @Volatile private var currentPath: String? = null
    @Volatile private var currentId: String = ""
    private var receiver: BroadcastReceiver? = null

    /** Go's path provider (mobile.TseShellBridge) and its volume extras (mobile.TseVolumeBridge). */
    inner class Provider : TseShellBridge, TseVolumeBridge {
        override fun resolveTseVolume(): String {
            val c = candidates()
            val p = (TseVolumeResolver.resolve(c, choice.load()) as? TseVolumeResolver.Result.Found)?.path ?: ""
            currentPath = p.ifEmpty { null }
            currentId = if (p.isEmpty()) "" else TseVolumeResolver.foundId(c, choice.load())
            wakeLock.set(TseWakeLockPolicy.shouldHold(TseShell.wanted(), p.isNotEmpty()))
            return p
        }

        override fun resolveTseVolumeId(): String = currentId

        override fun tseVolumeChoices(): String =
            TseVolumeResolver.choices(candidates(), choice.load()).joinToString("\n")

        override fun chooseTseVolume(id: String) {
            if (id.isNotEmpty()) choice.save(id)
        }
    }

    val provider = Provider()

    /** Go pushes [Mobile.tseShellWanted] changes here; register or drop to match. */
    val wantedListener = object : TseWantedListener {
        override fun onTseWanted(wanted: Boolean) {
            if (wanted) register() else unregister()
        }
    }

    private fun candidates(): List<TseVolumeResolver.Candidate> {
        val sm = context.getSystemService(Context.STORAGE_SERVICE) as? StorageManager
        return context.getExternalFilesDirs(null).map { f ->
            if (f == null) {
                TseVolumeResolver.Candidate(null, removable = false, emulated = false, mounted = false)
            } else {
                TseVolumeResolver.Candidate(
                    path = f.absolutePath,
                    removable = Environment.isExternalStorageRemovable(f),
                    emulated = Environment.isExternalStorageEmulated(f),
                    mounted = Environment.getExternalStorageState(f) == Environment.MEDIA_MOUNTED,
                    uuid = sm?.getStorageVolume(f)?.uuid,
                )
            }
        }
    }

    /** Start-up: listen for Go's wish, then follow it. Nothing is registered while it is false. */
    fun start() {
        Mobile.setTseVolumeBridge(provider)
        Mobile.setTseWantedListener(wantedListener)
        if (TseShell.wanted()) register()
    }

    @Synchronized
    fun register() {
        if (!TseShell.wanted() || receiver != null) return
        Mobile.setTseShellBridge(provider)
        Mobile.setTseShellEnabled(true)
        val r = object : BroadcastReceiver() {
            override fun onReceive(c: Context?, i: Intent?) {
                val path = i?.data?.path
                when (TseEventLogic.map(i?.action, path, currentPath)) {
                    TseEventLogic.Event.VOLUME_CHANGED -> native.volumeChanged()
                    TseEventLogic.Event.CARD_REMOVED -> {
                        wakeLock.set(false) // card gone: nothing to keep powered
                        native.cardRemoved()
                    }
                    TseEventLogic.Event.IGNORE -> Unit
                }
            }
        }
        val media = IntentFilter().apply {
            TseEventLogic.ACTIONS.forEach { addAction(it) }
            addDataScheme("file")
        }
        val usb = IntentFilter().apply { TseEventLogic.USB_ACTIONS.forEach { addAction(it) } }
        ContextCompat.registerReceiver(context, r, media, ContextCompat.RECEIVER_NOT_EXPORTED)
        ContextCompat.registerReceiver(context, r, usb, ContextCompat.RECEIVER_NOT_EXPORTED)
        receiver = r
        native.volumeChanged() // a card already in the slot at start
    }

    @Synchronized
    fun unregister() {
        val r = receiver ?: return
        receiver = null
        try {
            context.unregisterReceiver(r)
        } catch (_: IllegalArgumentException) {
        }
        wakeLock.set(false)
        currentPath = null
        currentId = ""
        Mobile.setTseShellEnabled(false)
        Mobile.setTseShellBridge(null)
    }

    /** Service stop: drop the listener too, so a late Go push cannot re-register. */
    fun stop() {
        Mobile.setTseWantedListener(null)
        Mobile.setTseVolumeBridge(null)
        unregister()
    }

    fun diagnosticsLine(): String = Mobile.tseShellDiagnostics()
}
