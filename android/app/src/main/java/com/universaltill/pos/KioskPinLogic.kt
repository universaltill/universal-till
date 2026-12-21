package com.universaltill.pos

/**
 * Pure decisions for the self-order screen pin (ut-docs#8000). No android.*
 * imports so it runs as a plain JVM unit test. A class, not an object: it
 * holds per-Activity state.
 *
 * The rules: the pin is requested only when Go says a manager can unpin
 * ([ready], Mobile.kioskPinReady), at most once per kiosk entry, and the
 * entry ends on every release.
 */
class KioskPinLogic {
    enum class Page { SELF_ORDER, MANAGER, OTHER }
    enum class Action { NONE, ENGAGE, RELEASE }
    enum class ResumeAction { REASSERT, WATCH, RELEASE }

    /** One startLockTask() per kiosk entry; reset by [onRelease]. */
    var requestedThisEntry = false
        private set
    var lastPage = Page.OTHER
        private set
    private var handoffShown = false

    companion object {
        const val ESCAPE_HOLD_MS = 3000L
        const val ESCAPE_CORNER_DP = 96

        fun classify(path: String): Page = when {
            path == "/self-order" || path.startsWith("/self-order/") -> Page.SELF_ORDER
            path == "/login" || path == "/settings" || path.startsWith("/settings/") -> Page.MANAGER
            else -> Page.OTHER
        }

        /** The PIN-gated sign-in route; null host means no-op. */
        fun escapeUrl(host: String?): String? =
            host?.takeIf { it.isNotBlank() }?.let { "http://$it/login?next=kiosk" }

        /** Physical top-right square, whatever the layout direction. */
        fun inEscapeCorner(x: Float, y: Float, width: Int, cornerPx: Int): Boolean =
            x >= width - cornerPx && y <= cornerPx
    }

    fun onPageFinished(page: Page, ready: Boolean, remoteUnlockOpen: Boolean): Action {
        lastPage = page
        return when (page) {
            Page.MANAGER -> Action.NONE
            Page.OTHER -> Action.RELEASE
            Page.SELF_ORDER -> when {
                remoteUnlockOpen -> Action.NONE
                // Already asked this entry: keep the pin. One failed
                // readiness read must not unpin a live kiosk (review M1).
                requestedThisEntry -> Action.NONE
                !ready -> Action.RELEASE
                else -> {
                    requestedThisEntry = true
                    Action.ENGAGE
                }
            }
        }
    }

    fun onResume(intended: Boolean, confirmed: Boolean): ResumeAction = when {
        !intended -> ResumeAction.RELEASE
        confirmed -> ResumeAction.REASSERT
        else -> ResumeAction.WATCH
    }

    /** Banner tap = one explicit request, even when already asked this entry. */
    fun onBannerTap(ready: Boolean, intended: Boolean): Boolean {
        if (!ready || !intended) return false
        requestedThisEntry = true
        return true
    }

    /** True once per entry: show the how-to-leave hand-off. */
    fun onPinConfirmed(): Boolean {
        if (handoffShown) return false
        handoffShown = true
        return true
    }

    fun onRelease() {
        requestedThisEntry = false
        handoffShown = false
    }

    fun escapeArmed(intended: Boolean): Boolean = intended || lastPage == Page.SELF_ORDER
}

/**
 * The kiosk entry as the PROCESS sees it (ADR-0251 follow-up, ut-docs#7999).
 * MainActivity keeps one instance in its companion object, not per Activity:
 * a language change calls AppCompatDelegate.setApplicationLocales(), which
 * recreates the Activity, and per-Activity state started again at "not
 * pinned, never asked" — onResume then released the pin the operator had
 * just accepted and the next self-order page asked Android again. A cold
 * start is a new process and starts fresh; a real finish ends the entry.
 * No android.* imports, so it runs as a plain JVM unit test.
 */
class KioskEntryState {
    /** Ask-once and hand-off-once decisions for this entry. */
    val logic = KioskPinLogic()

    /** The intended pin state (MainActivity.kioskPinned); read on the JavaBridge thread too. */
    @Volatile
    var pinned = false

    /** The Activity instance that owns the entry now (set in its onCreate). */
    private var owner: Any? = null

    /** From MainActivity.onCreate: this instance is now the entry's owner. */
    fun onActivityCreated(activity: Any) {
        owner = activity
    }

    /**
     * From MainActivity.onDestroy. Only a real finish (not a recreation for a
     * configuration or locale change, and not a system destroy of a
     * backgrounded Activity) of the CURRENT owner ends the entry: a late
     * onDestroy of an older instance, arriving after a newer one was created
     * and engaged the kiosk, must not unpin it. Returns true when it ended.
     */
    fun onActivityDestroyed(activity: Any, finishing: Boolean, changingConfigurations: Boolean): Boolean {
        if (activity !== owner || !finishing || changingConfigurations) return false
        owner = null
        pinned = false
        logic.onRelease()
        return true
    }
}
