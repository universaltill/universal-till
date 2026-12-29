package com.universaltill.pos

/** Pure system-bar policy, kept separate from Android APIs for JVM tests. */
object AndroidBarsPolicy {
    enum class Page { SELF_ORDER, MANAGER, OTHER }

    /** A remote unlock makes its /login page a visible-bars escape surface. */
    fun hideSystemBars(page: Page, fullscreenSetting: Boolean?, remoteUnlockWindowOpen: Boolean): Boolean =
        when {
            page == Page.SELF_ORDER -> true
            page == Page.MANAGER && remoteUnlockWindowOpen -> false
            else -> fullscreenSetting == true
        }
}
