package com.universaltill.pos

import android.content.Context
import android.net.Uri
import androidx.core.content.FileProvider
import java.io.File

/**
 * ut-docs#5190: the private file one camera photo goes to, and the address the
 * camera app may write it through (CaptureFileProvider). Apart from
 * MainActivity so CaptureShotTest can run it against the real provider.
 */
class CaptureShot private constructor(val file: File, val uri: Uri) {
    companion object {
        private const val MAX_AGE_MS = 60 * 60 * 1000L

        fun create(context: Context, nowMs: Long): CaptureShot {
            val dir = File(context.cacheDir, "captures").apply { mkdirs() }
            CaptureLogic.staleCaptures(dir.list()?.toList().orEmpty(), nowMs, MAX_AGE_MS)
                .forEach { File(dir, it).delete() }
            val file = File(dir, CaptureLogic.captureFileName(nowMs))
            return CaptureShot(file, FileProvider.getUriForFile(context, "${context.packageName}.captures", file))
        }
    }
}
