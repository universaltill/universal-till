package com.universaltill.pos

import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.ConcurrentHashMap

/**
 * A few lines of HTTP for the download tests: Android's class path has no
 * com.sun.net.httpserver. One request per connection. A body shorter than
 * its announced length ends with a closed connection, like a dropped line.
 */
internal class LoopbackHttpServer : AutoCloseable {
    class Exchange(val requestHeaders: Map<String, String>, private val out: OutputStream) {
        val responseHeaders = linkedMapOf<String, String>()

        fun respond(code: Int, length: Int, write: (OutputStream) -> Unit = {}) {
            val head = StringBuilder("HTTP/1.1 $code Test\r\nConnection: close\r\nContent-Length: $length\r\n")
            responseHeaders.forEach { (k, v) -> head.append("$k: $v\r\n") }
            out.write(head.append("\r\n").toString().toByteArray(Charsets.ISO_8859_1))
            write(out)
            out.flush()
        }
    }

    private val socket = ServerSocket(0, 16, InetAddress.getByName("127.0.0.1"))
    private val handlers = ConcurrentHashMap<String, (Exchange) -> Unit>()
    val port: Int get() = socket.localPort

    init {
        Thread({
            while (!socket.isClosed) {
                val client = try { socket.accept() } catch (_: java.io.IOException) { break }
                try { client.use(::serve) } catch (_: Throwable) { /* the client sees a closed connection */ }
            }
        }, "loopback-http").apply { isDaemon = true }.start()
    }

    fun handle(path: String, handler: (Exchange) -> Unit) { handlers[path] = handler }

    private fun serve(client: Socket) {
        val lines = readHead(client.getInputStream()).split("\r\n")
        val path = lines.first().split(" ")[1]
        val headers = java.util.TreeMap<String, String>(String.CASE_INSENSITIVE_ORDER)
        lines.drop(1).filter { ':' in it }.forEach { headers[it.substringBefore(':').trim()] = it.substringAfter(':').trim() }
        handlers.getValue(path)(Exchange(headers, client.getOutputStream()))
    }

    private fun readHead(input: InputStream): String {
        val buf = ByteArrayOutputStream()
        while (!buf.toString("ISO-8859-1").endsWith("\r\n\r\n")) {
            val b = input.read()
            if (b < 0) break
            buf.write(b)
        }
        return buf.toString("ISO-8859-1")
    }

    override fun close() = socket.close()
}
