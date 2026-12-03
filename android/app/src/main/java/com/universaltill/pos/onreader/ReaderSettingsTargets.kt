package com.universaltill.pos.onreader

/**
 * ADR-0235 D7: "Reader settings" opens one of FOUR exact URL constants held here. The page only ever names a generic
 * token; the URL is looked up, compared as a full string, never built from input (no query, no fragment, so
 * `bypass_admin_menu_passcode` can never be passed). The Stripe names live ONLY in Kotlin (core stays neutral).
 */
object ReaderSettingsTargets {
    private val urls =
        mapOf(
            "reader_settings" to "stripe://settings/",
            "network" to "stripe://settings/network/",
            "registration" to "stripe://settings/registration_code/",
            "appearance" to "stripe://settings/appearance/",
        )

    val names: Set<String> get() = urls.keys

    /** The exact constant for [name], or null for anything not on the list (including "" and look-alikes). */
    fun urlFor(name: String): String? = urls[name]

    /** The shell-intercepted page link: /reader/open/<name>. null when the path is not exactly that shape. */
    fun nameFromPath(path: String): String? {
        val prefix = "/reader/open/"
        if (!path.startsWith(prefix)) return null
        val n = path.substring(prefix.length)
        return if (n in urls) n else null
    }
}
