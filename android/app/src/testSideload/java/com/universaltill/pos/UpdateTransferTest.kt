package com.universaltill.pos

import java.io.File
import java.util.concurrent.atomic.AtomicInteger
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Test

class UpdateTransferTest {
    private val body = ByteArray(128 * 1024) { (it % 251).toByte() }

    @Test fun downloadsNormallyAndRenamesOnlyCompleteFile() = withServer { server ->
        server.handle("/apk") { e ->
            e.responseHeaders["ETag"] = "v1"
            e.responseHeaders["Accept-Ranges"] = "bytes"
            e.respond(200, body.size) { it.write(body) }
        }
        val (part, target) = files()
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
        assertEquals(false, part.exists())
    }

    @Test fun resumesAfterCutHalfwayAndDoesNotDuplicateBytes() = withServer { server ->
        val requests = AtomicInteger()
        server.handle("/apk") { e ->
            val n = requests.incrementAndGet()
            e.responseHeaders["ETag"] = "v1"
            e.responseHeaders["Accept-Ranges"] = "bytes"
            if (n == 1) {
                e.respond(200, body.size) { it.write(body, 0, body.size / 2) }
            } else {
                assertEquals("bytes=${body.size / 2}-", e.requestHeaders["Range"])
                assertEquals("v1", e.requestHeaders["If-Range"])
                e.responseHeaders["Content-Range"] = "bytes ${body.size / 2}-${body.lastIndex}/${body.size}"
                e.respond(206, (body.size - body.size / 2)) { it.write(body, body.size / 2, body.size - body.size / 2) }
            }
        }
        val (part, target) = files()
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true, retryWait = { _ -> })
        assertArrayEquals(body, target.readBytes())
        assertEquals(2, requests.get())
    }

    // Shop Wi-Fi that drops again and again but moves on each time.
    @Test fun aLineThatKeepsMovingGetsThere() = withServer { server ->
        val chunk = 4
        val requests = AtomicInteger()
        server.handle("/apk") { e ->
            requests.incrementAndGet()
            val from = e.requestHeaders["Range"]?.removePrefix("bytes=")?.removeSuffix("-")?.toInt() ?: 0
            e.responseHeaders["ETag"] = "v1"
            if (from > 0) e.responseHeaders["Content-Range"] = "bytes $from-${long.lastIndex}/${long.size}"
            e.respond(if (from > 0) 206 else 200, long.size - from) { it.write(long, from, minOf(chunk, long.size - from)) }
        }
        val (part, target) = files()
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true, retryWait = { _ -> })
        assertArrayEquals(long, target.readBytes())
        assertEquals(long.size / chunk, requests.get())
    }

    // The line is gone: it ends with a failure, and what is there stays for the next try.
    @Test fun aDeadLineFailsAndKeepsThePart() = withServer { server ->
        val waits = mutableListOf<Long>()
        val requests = AtomicInteger()
        server.handle("/apk") { e ->
            requests.incrementAndGet()
            e.responseHeaders["ETag"] = "v1"
            e.responseHeaders["Content-Range"] = "bytes 3-${body.lastIndex}/${body.size}"
            e.respond(206, body.size - 3)
        }
        val (part, target) = files()
        part.writeBytes(body.copyOf(3))
        File(part.parentFile, part.name + ".etag").writeText("v1")
        expectFailure { UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true, retryWait = { waits += it }) }
        assertEquals(UpdateLogic.RETRY_WAIT_SECONDS, waits)
        assertEquals(5, requests.get())
        assertEquals(3L, part.length())
    }

    @Test fun restartsFromZeroWhenServerDoesNotSupportRanges() = withServer { server ->
        val requests = AtomicInteger()
        server.handle("/apk") { e ->
            requests.incrementAndGet()
            assertEquals("bytes=3-", e.requestHeaders["Range"])
            e.respond(200, body.size) { it.write(body) }
        }
        val (part, target) = files()
        part.writeBytes(byteArrayOf(9, 8, 7))
        File(part.parentFile, part.name + ".etag").writeText("old")
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
        assertEquals(1, requests.get())
    }

    @Test fun rejectsWrongLengthAndHttpRedirectTarget() = withServer { server ->
        server.handle("/short") { e ->
            e.respond(200, (body.size + 2)) { it.write(body) }
        }
        server.handle("/redirect") { e ->
            e.responseHeaders["Location"] = "http://example.invalid/apk"
            e.respond(302, 0)
        }
        val (part, target) = files()
        expectFailure {
            UpdateTransfer.download(url(server, "/short"), part, target, allowLoopbackHttpForTest = true, retryWait = { _ -> })
        }
        expectFailure {
            UpdateTransfer.download(url(server, "/redirect"), part, target, allowLoopbackHttpForTest = true)
        }
        assertEquals(false, target.exists())
    }

    @Test fun changedValidatorDiscardsOldPart() = withServer { server ->
        server.handle("/apk") { e ->
            assertEquals("bytes=100-", e.requestHeaders["Range"])
            assertEquals("old", e.requestHeaders["If-Range"])
            e.responseHeaders["ETag"] = "new"
            e.responseHeaders["Accept-Ranges"] = "bytes"
            e.respond(200, body.size) { it.write(body) }
        }
        val (part, target) = files()
        part.writeBytes(ByteArray(100) { 4 })
        File(part.parentFile, part.name + ".etag").writeText("old")
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
    }

    private val long = ByteArray(40) { it.toByte() }

    private fun files(): Pair<File, File> {
        val dir = java.nio.file.Files.createTempDirectory("update-transfer-test").toFile()
        return File(dir, "update.apk.part") to File(dir, "update.apk")
    }

    private fun url(server: LoopbackHttpServer, path: String) = "http://127.0.0.1:${server.port}$path"

    private fun expectFailure(block: () -> Unit) {
        try { block() } catch (_: Exception) { return }
        throw AssertionError("expected transfer failure")
    }

    private fun withServer(block: (LoopbackHttpServer) -> Unit) = LoopbackHttpServer().use(block)
}
