package com.universaltill.pos

/**
 * Routes that show or take card secrets (PIN, PUK, the one-time record sheet).
 * While one of them is on screen the window carries FLAG_SECURE (no
 * screenshot, no recents thumbnail, no screen capture of the diagnostics
 * stream). Exact path or subtree, never a bare prefix. Pure, JVM-tested.
 */
object TseSecureRoutes {
    private val ROOTS = listOf("/ui/fiscal/device/setup", "/ui/fiscal/device/unblock")

    fun isSecure(path: String?): Boolean {
        if (path.isNullOrEmpty()) return false
        val p = path.trimEnd('/')
        return ROOTS.any { p == it || p.startsWith("$it/") }
    }
}
