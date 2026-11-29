package com.universaltill.pos

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Environment
import androidx.core.content.ContextCompat
import java.util.concurrent.Executors
import mobile.Mobile
import mobile.TseShellBridge

/**
 * ADR-0229 Decision 3 (still Proposed; ships dark, ut-docs#7327): the thin
 * Kotlin shell for a TSE card on removable storage. It resolves the
 * app-specific directory on the removable volume and forwards attach/detach
 * events to Go; it contains no signing logic, never reads or writes the card,
 * requests no storage permission (never MANAGE_EXTERNAL_STORAGE) and does not
 * open the USB device.
 *
 * Off by default ([ENABLED]); while off nothing is registered. Nothing says it
 * works: the iMin port and Android 11+ O_DIRECT behaviour are unverified.
 */
object TseShell {
    /** The flag. Default OFF; flipping it is a build decision until ADR-0229 D3 is accepted. */
    const val ENABLED = false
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

class TseShellController(private val context: Context, private val native: TseNative = MobileTseNative()) {
    @Volatile private var currentPath: String? = null
    private var receiver: BroadcastReceiver? = null

    /** Go's path provider (mobile.TseShellBridge). */
    val provider = object : TseShellBridge {
        override fun resolveTseVolume(): String {
            val r = TseVolumeResolver.resolve(candidates(), null)
            val p = (r as? TseVolumeResolver.Result.Found)?.path ?: ""
            currentPath = p.ifEmpty { null }
            return p
        }
    }

    private fun candidates(): List<TseVolumeResolver.Candidate> =
        context.getExternalFilesDirs(null).map { f ->
            if (f == null) {
                TseVolumeResolver.Candidate(null, removable = false, emulated = false, mounted = false)
            } else {
                TseVolumeResolver.Candidate(
                    path = f.absolutePath,
                    removable = Environment.isExternalStorageRemovable(f),
                    emulated = Environment.isExternalStorageEmulated(f),
                    mounted = Environment.getExternalStorageState(f) == Environment.MEDIA_MOUNTED,
                )
            }
        }

    fun register() {
        if (!TseShell.ENABLED || receiver != null) return
        Mobile.setTseShellBridge(provider)
        Mobile.setTseShellEnabled(true)
        val r = object : BroadcastReceiver() {
            override fun onReceive(c: Context?, i: Intent?) {
                val path = i?.data?.path
                when (TseEventLogic.map(i?.action, path, currentPath)) {
                    TseEventLogic.Event.VOLUME_CHANGED -> native.volumeChanged()
                    TseEventLogic.Event.CARD_REMOVED -> native.cardRemoved()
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

    fun unregister() {
        val r = receiver ?: return
        receiver = null
        try {
            context.unregisterReceiver(r)
        } catch (_: IllegalArgumentException) {
        }
        Mobile.setTseShellEnabled(false)
        Mobile.setTseShellBridge(null)
    }

    fun diagnosticsLine(): String = Mobile.tseShellDiagnostics()
}
