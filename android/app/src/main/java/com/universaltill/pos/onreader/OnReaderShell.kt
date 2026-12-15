package com.universaltill.pos.onreader

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Intent
import android.net.Uri
import android.util.Log
import android.webkit.CookieManager
import android.webkit.WebView
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors
import mobile.Mobile

/**
 * ut-docs#7093 / ADR-0235 D5 + D7: the WebView-side wiring of the on-reader app. MainActivity calls into it ONLY when
 * `BuildConfig.ON_READER_APP` is true; every other flavor never reaches this class. The decisions are in
 * [OnReaderShellLogic] (pure, JVM-tested); this file only touches the platform.
 *
 *  - the per-process shell cookie (`Mobile.shellCookie()`) is installed in the WebView's CookieManager BEFORE the first
 *    `loadUrl`, never put in a URL or a log (without it Go answers 403 to everything but GET /healthz);
 *  - a `/reader/open/<name>` link is intercepted: Go is asked (`POST /api/reader/open-settings` with the WebView's own
 *    cookie; Go enforces the manager permission) and ONLY on 204 one of the four exact constants of
 *    [ReaderSettingsTargets] is launched. Nothing from the page reaches an Intent;
 *  - `window.utReaderResume()` is pinged from onStart so a payment verdict that landed while the Stripe Reader app was
 *    in front is shown at once.
 */
class OnReaderShell(private val activity: Activity) {
    private val io = Executors.newSingleThreadExecutor()

    /**
     * Installs the shell cookie for [address] ("127.0.0.1:<port>") then runs [then] on the main thread. When Go has no
     * cookie to give (it is "" off the reader channel) [onRefused] runs instead and nothing is loaded: the server would
     * refuse every page anyway, and the start-failure screen says so.
     */
    fun installCookie(address: String, then: () -> Unit, onRefused: () -> Unit) {
        val value = try { Mobile.shellCookie() } catch (_: Throwable) { "" }
        val header = OnReaderShellLogic.cookieHeader(value)
        if (header == null) {
            Log.w(TAG, "on-reader: no shell cookie from Go; the till page is not loaded")
            return onRefused()
        }
        val cm = CookieManager.getInstance()
        cm.setCookie(OnReaderShellLogic.cookieUrl(address), header) {
            cm.flush()
            activity.runOnUiThread(then)
        }
    }

    /**
     * true = this navigation was an on-reader settings link and is handled here (the WebView stays put). [address] is the
     * till's own loopback authority, already checked equal to the target's by the caller.
     */
    fun interceptNavigation(target: Uri, address: String): Boolean {
        val path = target.path ?: return false
        if (!OnReaderShellLogic.isOpenLink(path)) return false
        // A look-alike under the prefix (unknown name, extra segments, query) is swallowed, never navigated or launched.
        val name = ReaderSettingsTargets.nameFromPath(path)
        if (name == null || !target.query.isNullOrEmpty() || !target.fragment.isNullOrEmpty()) return true
        val url = ReaderSettingsTargets.urlFor(name) ?: return true
        io.execute {
            val allowed =
                try {
                    askGo(address, name)
                } catch (e: Exception) {
                    Log.w(TAG, "on-reader: open-settings check failed (${e.javaClass.simpleName})")
                    false
                }
            if (!allowed) return@execute
            activity.runOnUiThread {
                try {
                    activity.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
                } catch (_: ActivityNotFoundException) {
                    Log.w(TAG, "on-reader: no handler for the reader settings screen '$name'")
                } catch (_: SecurityException) {
                    Log.w(TAG, "on-reader: reader settings screen '$name' refused")
                }
            }
        }
        return true
    }

    private fun askGo(address: String, name: String): Boolean {
        val base = OnReaderShellLogic.cookieUrl(address)
        val conn = URL("$base/api/reader/open-settings").openConnection() as HttpURLConnection
        try {
            conn.requestMethod = "POST"
            conn.instanceFollowRedirects = false
            conn.connectTimeout = 5_000
            conn.readTimeout = 5_000
            conn.doOutput = true
            conn.setRequestProperty("Content-Type", "application/x-www-form-urlencoded")
            CookieManager.getInstance().getCookie("$base/")?.let { conn.setRequestProperty("Cookie", it) }
            conn.outputStream.use { it.write(OnReaderShellLogic.formBody(name).toByteArray(Charsets.UTF_8)) }
            return OnReaderShellLogic.mayLaunch(conn.responseCode)
        } finally {
            conn.disconnect()
        }
    }

    /** onStart: tell the page it is visible again (reader.js re-reads the basket while a payment is open). */
    fun resumePing(webView: WebView) {
        try {
            webView.evaluateJavascript(OnReaderShellLogic.RESUME_JS, null)
        } catch (_: Throwable) {
            // The page may not be loaded yet; its own visibilitychange/pageshow handlers cover that case.
        }
    }

    private companion object {
        const val TAG = "OnReaderShell"
    }
}

/** The pure rules of [OnReaderShell], pinned by JVM tests. */
object OnReaderShellLogic {
    const val COOKIE_NAME = "ut_shell"
    const val OPEN_PREFIX = "/reader/open/"
    const val RESUME_JS = "window.utReaderResume && window.utReaderResume()"
    private val valueRe = Regex("^[0-9a-f]{64}$")

    /** The Set-Cookie string for the shell cookie, or null for anything that is not Go's 64-hex value. */
    fun cookieHeader(value: String?): String? =
        if (value != null && valueRe.matches(value)) "$COOKIE_NAME=$value; HttpOnly; SameSite=Strict" else null

    /** The cookie's origin: the loopback authority only, plain http (loopback has no TLS). */
    fun cookieUrl(address: String): String = "http://$address"

    fun isOpenLink(path: String): Boolean = path.startsWith(OPEN_PREFIX)

    /** The form body Go reads (`name`); the name is one of the four allowlisted tokens, so no encoding is needed. */
    fun formBody(name: String): String {
        require(name in ReaderSettingsTargets.names) { "not an allowlisted target" }
        return "name=$name"
    }

    /** Only 204 means "a manager asked": 403 (cashier), 404 (not the reader app), 400 and anything else launch nothing. */
    fun mayLaunch(httpStatus: Int): Boolean = httpStatus == 204
}
