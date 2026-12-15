package com.universaltill.pos.onreader

import android.os.Handler
import android.os.Looper
import java.util.concurrent.Executor
import java.util.concurrent.Executors

/** Posts a block to run on the main thread (injected so the adapter is JVM-testable with a direct poster). */
fun interface MainPoster {
    fun post(block: () -> Unit)
}

object OnReaderThreads {
    fun mainPoster(): MainPoster {
        val h = Handler(Looper.getMainLooper())
        return MainPoster { block -> if (Looper.myLooper() == Looper.getMainLooper()) block() else h.post { block() } }
    }

    fun io(): Executor = Executors.newSingleThreadExecutor()
}
