package com.universaltill.pos

import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL

/** Blocking, Android-free transfer engine. The app wrapper owns its worker and cancellation. */
internal object UpdateTransfer {
    data class Progress(val bytes: Long, val total: Long?)
    private class TransferFailure(message: String) : IOException(message)

    @Volatile private var active: HttpURLConnection? = null

    fun cancelActive() { active?.disconnect() }

    fun download(
        url: String,
        part: File,
        target: File,
        allowLoopbackHttpForTest: Boolean = false,
        retryWait: (Long) -> Unit = { Thread.sleep(it * 1000) },
        progress: (Progress) -> Unit = {},
    ) {
        val meta = File(part.parentFile, part.name + ".etag")
        var retries = 0
        while (true) {
            val before = part.length()
            try {
                transfer(url, part, target, meta, allowLoopbackHttpForTest, progress)
                return
            } catch (e: IOException) {
                if (e is TransferFailure) throw e
                // A try that brought the file further starts a new count: a slow line that keeps moving gets there.
                if (part.length() > before) retries = 0
                val waitSeconds = UpdateLogic.retryWaitSeconds(retries) ?: throw e
                retries++
                retryWait(waitSeconds)
            }
        }
    }

    private fun transfer(
        rawUrl: String,
        part: File,
        target: File,
        meta: File,
        allowLoopbackHttpForTest: Boolean,
        progress: (Progress) -> Unit,
    ) {
        var url = URL(rawUrl)
        repeat(6) { redirectCount ->
            val localTestHttp = allowLoopbackHttpForTest && url.host in setOf("127.0.0.1", "localhost", "::1")
            if (url.protocol != "https" && !localTestHttp) throw TransferFailure("https required")
            val offset = part.takeIf { it.isFile }?.length() ?: 0L
            val savedValidator = meta.takeIf { it.isFile }?.readText()?.takeIf { it.isNotBlank() }
            val conn = (url.openConnection() as HttpURLConnection).apply {
                instanceFollowRedirects = false
                connectTimeout = 15_000
                readTimeout = 30_000
                requestMethod = "GET"
                if (offset > 0 && savedValidator != null) {
                    setRequestProperty("Range", "bytes=$offset-")
                    setRequestProperty("If-Range", savedValidator)
                }
            }
            active = conn
            try {
                val code = conn.responseCode
                if (code in 300..399) {
                    if (redirectCount == 5) throw TransferFailure("too many redirects")
                    val location = conn.getHeaderField("Location") ?: throw TransferFailure("redirect missing location")
                    url = URL(url, location)
                    val localRedirectHttp = allowLoopbackHttpForTest && url.host in setOf("127.0.0.1", "localhost", "::1")
                    if (url.protocol != "https" && !localRedirectHttp) throw TransferFailure("https redirect refused")
                    return@repeat
                }
                if (code == 416 && offset > 0) {
                    part.delete()
                    meta.delete()
                    return@repeat
                }
                if (code !in setOf(HttpURLConnection.HTTP_OK, HttpURLConnection.HTTP_PARTIAL)) throw TransferFailure("HTTP $code")

                val responseValidator = conn.getHeaderField("ETag") ?: conn.getHeaderField("Last-Modified")
                val resumed = code == HttpURLConnection.HTTP_PARTIAL &&
                    UpdateLogic.shouldResume(offset, supportsRanges = true, validatorMatches = savedValidator != null && responseValidator == savedValidator)
                if (code == HttpURLConnection.HTTP_PARTIAL && !resumed) throw TransferFailure("invalid range response")
                val range = if (resumed) Regex("^bytes (\\d+)-(\\d+)/(\\d+)$").matchEntire(conn.getHeaderField("Content-Range") ?: "") else null
                if (resumed && (range == null || range.groupValues[1].toLongOrNull() != offset)) throw TransferFailure("invalid content range")
                if (!resumed && offset > 0) part.delete()
                val start = if (resumed) offset else 0L
                val contentRangeTotal = range?.groupValues?.get(3)?.toLongOrNull()
                val responseLength = conn.contentLengthLong
                val expectedTotal = contentRangeTotal ?: if (responseLength >= 0) start + responseLength else null
                val free = part.parentFile?.usableSpace ?: Long.MAX_VALUE
                if (expectedTotal != null && free < expectedTotal - start) throw TransferFailure("no space left on device")
                if (responseValidator != null) meta.writeText(responseValidator) else meta.delete()

                val output = FileOutputStream(part, resumed)
                try {
                    conn.inputStream.use { input ->
                        val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
                        var written = start
                        var nextReport = System.nanoTime()
                        while (true) {
                            val n = input.read(buffer)
                            if (n < 0) break
                            output.write(buffer, 0, n)
                            written += n
                            val now = System.nanoTime()
                            if (now >= nextReport) {
                                progress(Progress(written, expectedTotal))
                                nextReport = now + 1_000_000_000L
                            }
                        }
                        output.fd.sync()
                        if (responseLength >= 0 && written - start != responseLength) throw IOException("content length mismatch")
                        if (expectedTotal == null || written != expectedTotal) throw IOException("total length mismatch")
                    }
                } finally { output.close() }
                if (target.exists() && !target.delete()) throw TransferFailure("cannot replace update file")
                if (!part.renameTo(target)) throw TransferFailure("cannot finalize update file")
                meta.delete()
                progress(Progress(target.length(), target.length()))
                return
            } finally {
                if (active === conn) active = null
                conn.disconnect()
            }
        }
        throw IOException("redirect loop")
    }
}
