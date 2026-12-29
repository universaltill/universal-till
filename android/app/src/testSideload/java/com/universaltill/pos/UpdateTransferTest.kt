package com.universaltill.pos

import com.sun.net.httpserver.HttpServer
import java.io.File
import java.net.InetSocketAddress
import java.util.concurrent.atomic.AtomicInteger
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Test

class UpdateTransferTest {
    private val body = ByteArray(128 * 1024) { (it % 251).toByte() }

    @Test fun downloadsNormallyAndRenamesOnlyCompleteFile() = withServer { server ->
        server.createContext("/apk") { exchange ->
            exchange.responseHeaders.add("ETag", "v1")
            exchange.responseHeaders.add("Accept-Ranges", "bytes")
            exchange.sendResponseHeaders(200, body.size.toLong())
            exchange.responseBody.use { it.write(body) }
        }
        val (part, target) = files()
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
        assertEquals(false, part.exists())
    }

    @Test fun resumesAfterCutHalfwayAndDoesNotDuplicateBytes() = withServer { server ->
        val requests = AtomicInteger()
        server.createContext("/apk") { e ->
            val n = requests.incrementAndGet()
            e.responseHeaders.add("ETag", "v1")
            e.responseHeaders.add("Accept-Ranges", "bytes")
            if (n == 1) {
                e.sendResponseHeaders(200, body.size.toLong())
                e.responseBody.use { it.write(body, 0, body.size / 2) }
            } else {
                assertEquals("bytes=${body.size / 2}-", e.requestHeaders.getFirst("Range"))
                assertEquals("v1", e.requestHeaders.getFirst("If-Range"))
                e.responseHeaders.add("Content-Range", "bytes ${body.size / 2}-${body.lastIndex}/${body.size}")
                e.sendResponseHeaders(206, (body.size - body.size / 2).toLong())
                e.responseBody.use { it.write(body, body.size / 2, body.size - body.size / 2) }
            }
        }
        val (part, target) = files()
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true, retryWait = { _ -> })
        assertArrayEquals(body, target.readBytes())
        assertEquals(2, requests.get())
    }

    @Test fun restartsFromZeroWhenServerDoesNotSupportRanges() = withServer { server ->
        val requests = AtomicInteger()
        server.createContext("/apk") { e ->
            requests.incrementAndGet()
            assertEquals("bytes=3-", e.requestHeaders.getFirst("Range"))
            e.sendResponseHeaders(200, body.size.toLong())
            e.responseBody.use { it.write(body) }
        }
        val (part, target) = files()
        part.writeBytes(byteArrayOf(9, 8, 7))
        File(part.parentFile, part.name + ".etag").writeText("old")
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
        assertEquals(1, requests.get())
    }

    @Test fun rejectsWrongLengthAndHttpRedirectTarget() = withServer { server ->
        server.createContext("/short") { e ->
            e.sendResponseHeaders(200, (body.size + 2).toLong())
            e.responseBody.use { it.write(body) }
        }
        server.createContext("/redirect") { e ->
            e.responseHeaders.add("Location", "http://example.invalid/apk")
            e.sendResponseHeaders(302, -1)
            e.close()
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
        server.createContext("/apk") { e ->
            assertEquals("bytes=100-", e.requestHeaders.getFirst("Range"))
            assertEquals("old", e.requestHeaders.getFirst("If-Range"))
            e.responseHeaders.add("ETag", "new")
            e.responseHeaders.add("Accept-Ranges", "bytes")
            e.sendResponseHeaders(200, body.size.toLong())
            e.responseBody.use { it.write(body) }
        }
        val (part, target) = files()
        part.writeBytes(ByteArray(100) { 4 })
        File(part.parentFile, part.name + ".etag").writeText("old")
        UpdateTransfer.download(url(server, "/apk"), part, target, allowLoopbackHttpForTest = true)
        assertArrayEquals(body, target.readBytes())
    }

    private fun files(): Pair<File, File> {
        val dir = createTempDir(prefix = "update-transfer-test")
        return File(dir, "update.apk.part") to File(dir, "update.apk")
    }

    private fun url(server: HttpServer, path: String) = "http://127.0.0.1:${server.address.port}$path"

    private fun expectFailure(block: () -> Unit) {
        try { block() } catch (_: Exception) { return }
        throw AssertionError("expected transfer failure")
    }

    private inline fun withServer(block: (HttpServer) -> Unit) {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.start()
        try { block(server) } finally { server.stop(0) }
    }
}
