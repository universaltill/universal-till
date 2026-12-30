package com.universaltill.pos

import android.content.Context
import java.io.File

/** One process-wide worker; listeners may detach and reattach as Activities are recreated. */
internal object UpdateDownloader {
    data class Snapshot(val running: Boolean, val bytes: Long, val total: Long?, val finished: File?, val error: String?)
    private val lock = Any()
    private var worker: Thread? = null
    private var current = Snapshot(false, 0, null, null, null)
    private val listeners = LinkedHashSet<(Snapshot) -> Unit>()
    private var restartRequested = false
    private var lastProgressAt = 0L
    private var ticker: java.util.concurrent.ScheduledFuture<*>? = null
    private val tickerExecutor = java.util.concurrent.ScheduledThreadPoolExecutor(1) { r -> Thread(r, "update-progress").apply { isDaemon = true } }

    fun snapshot(): Snapshot = synchronized(lock) { current }

    fun addListener(listener: (Snapshot) -> Unit) = synchronized(lock) { listeners.add(listener) }
    fun removeListener(listener: (Snapshot) -> Unit) = synchronized(lock) { listeners.remove(listener) }

    /** Forgets a finished file, so the next start downloads the release of today. */
    fun forgetFinished() = synchronized(lock) {
        if (worker?.isAlive != true) current = Snapshot(false, 0, null, null, null)
    }

    fun start(context: Context, url: String): Snapshot {
        synchronized(lock) {
            if (worker?.isAlive == true) {
                if (UpdateLogic.shouldRestartOnPress(true, android.os.SystemClock.elapsedRealtime(), lastProgressAt)) {
                    restartRequested = true
                    UpdateTransfer.cancelActive()
                    worker?.interrupt()
                }
                return current
            }
            val target = File(context.applicationContext.filesDir, "unitill-pos-update.apk")
            val part = File(context.applicationContext.filesDir, "unitill-pos-update.apk.part")
            if (current.finished?.absolutePath == target.absolutePath && target.isFile && !part.exists()) return current
            if (!UpdateLogic.tryAcquireDownload()) return current
            restartRequested = false
            lastProgressAt = android.os.SystemClock.elapsedRealtime()
            current = Snapshot(true, part.takeIf { it.exists() }?.length() ?: 0, null, null, null)
            publishLocked()
            ticker?.cancel(false)
            ticker = tickerExecutor.scheduleAtFixedRate({
                    synchronized(lock) {
                        if (worker?.isAlive == true && UpdateLogic.isStuck(android.os.SystemClock.elapsedRealtime(), lastProgressAt)) {
                            // The transfer goes on from what it has, a few times, and then reports the failure.
                            UpdateTransfer.cancelActive()
                        }
                        if (worker?.isAlive == true) publishLocked()
                    }
                }, 1, 1, java.util.concurrent.TimeUnit.SECONDS)
            worker = Thread({
                // Overwritten on success and on a caught failure; an "interrupted" answer otherwise.
                var result = Snapshot(false, 0, null, null, UpdateLogic.errorCodeFor("interrupted"))
                try {
                    while (true) {
                        try {
                            UpdateTransfer.download(url, part, target, retryWait = { seconds ->
                                Thread.sleep(seconds * 1000)
                                // The wait is not a stall: the next try gets its full time.
                                synchronized(lock) { lastProgressAt = android.os.SystemClock.elapsedRealtime() }
                            }, progress = { p ->
                                synchronized(lock) {
                                    lastProgressAt = android.os.SystemClock.elapsedRealtime()
                                    current = Snapshot(true, p.bytes, p.total, null, null)
                                    publishLocked()
                                }
                            })
                            result = Snapshot(false, target.length(), target.length(), target, null)
                            break
                        } catch (e: Throwable) {
                            val retryFromPress = synchronized(lock) {
                                if (restartRequested) {
                                    restartRequested = false
                                    lastProgressAt = android.os.SystemClock.elapsedRealtime()
                                    true
                                } else false
                            }
                            if (retryFromPress) continue
                            throw e
                        }
                    }
                } catch (e: Throwable) {
                    result = Snapshot(false, part.takeIf { it.exists() }?.length() ?: 0, null, null, UpdateLogic.errorCodeFor(e.javaClass.name + ": " + e.message))
                } finally {
                    synchronized(lock) {
                        worker = null
                        ticker?.cancel(false)
                        ticker = null
                        UpdateLogic.releaseDownload()
                        current = result
                        publishLocked()
                    }
                }
            }, "self-update-download").apply { isDaemon = true }
            try {
                worker?.start()
            } catch (t: Throwable) {
                worker = null
                ticker?.cancel(false)
                ticker = null
                UpdateLogic.releaseDownload()
                current = Snapshot(false, 0, null, null, UpdateLogic.errorCodeFor(t.javaClass.name + ": " + t.message))
                publishLocked()
            }
            return current
        }
    }

    private fun publishLocked() { listeners.toList().forEach { runCatching { it(current) } } }
}
