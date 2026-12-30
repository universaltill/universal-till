package com.universaltill.pos

/** Pure system-bar policy, kept separate from Android APIs for JVM tests. */
object AndroidBarsPolicy {
    /** A remote unlock makes its /login page a visible-bars escape surface. */
    fun hideSystemBars(page: KioskPinLogic.Page, fullscreenSetting: Boolean?, remoteUnlockWindowOpen: Boolean): Boolean =
        when {
            page == KioskPinLogic.Page.SELF_ORDER -> true
            page == KioskPinLogic.Page.MANAGER && remoteUnlockWindowOpen -> false
            else -> fullscreenSetting == true
        }
}
