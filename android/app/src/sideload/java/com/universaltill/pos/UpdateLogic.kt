package com.universaltill.pos

/** ut-docs#5436 / ADR-0179: the verdict on an APK about to go to the installer. */
sealed interface ApkCheck {
    /** Pinned signer matched. */
    data class Accept(val digest: String) : ApkCheck

    /** Dormant: no pin compiled in (package and version checks still passed). */
    object AcceptUnpinned : ApkCheck

    /**
     * [cls] is the closed class reported to the fleet roster (ut-docs#5446);
     * [reason] is the detailed text for logcat and the page only and must
     * never leave the device (it carries digests and foreign package names).
     */
    data class Refuse(val cls: RefuseClass, val reason: String) : ApkCheck
}

/**
 * ut-docs#5446: why an update APK was refused. [wire] is what
 * `Mobile.reportAndroidUpdateRefused` sends; it mirrors the closed set in Go's
 * internal/androidupdate (`classes`), which pins it with a test.
 */
enum class RefuseClass(val wire: String) {
    UNREADABLE_APK("unreadable_apk"),
    WRONG_PACKAGE("wrong_package"),
    NOT_NEWER("not_newer"),
    SIGNER_UNREADABLE("signer_unreadable"),
    MULTIPLE_SIGNERS("multiple_signers"),
    SIGNER_NOT_PINNED("signer_not_pinned"),
    CHECK_ERROR("check_error"),
}

/** ut-docs#6551: what to do before handing an APK to the system installer. */
enum class InstallPreflight { PROCEED, NEEDS_PERMISSION }

/**
 * ut-docs#6551: what to do once [UpdateLogic.checkUpdateApk] answered. A nightly
 * prefetch never installs: it keeps the verified download for a manager's tap.
 */
enum class AfterCheck { INSTALL, KEEP_READY, CLEANUP }

/** ut-docs#6551: what coming back from Android's "install unknown apps" screen means. */
enum class PermissionResume { GRANTED, STILL_DENIED }

/**
 * The pure decisions behind the in-app Android update (ut-docs#1541,
 * ut-docs#4312). No Android types on purpose: [MainActivity] supplies the
 * device facts, and these run as plain JVM unit tests (src/test).
 */
object UpdateLogic {
    const val DOWNLOAD_STUCK_MS = 15_000L
    val RETRY_WAIT_SECONDS = listOf(2L, 5L, 10L, 20L)
    private val downloadGate = java.util.concurrent.atomic.AtomicBoolean(false)

    fun shouldResume(partLength: Long, supportsRanges: Boolean, validatorMatches: Boolean): Boolean =
        partLength > 0 && supportsRanges && validatorMatches

    fun retryWaitSeconds(retryIndex: Int): Long? = RETRY_WAIT_SECONDS.getOrNull(retryIndex)

    fun isStuck(nowMs: Long, lastProgressMs: Long): Boolean = nowMs - lastProgressMs >= DOWNLOAD_STUCK_MS

    fun shouldRestartOnPress(running: Boolean, nowMs: Long, lastProgressMs: Long): Boolean =
        running && isStuck(nowMs, lastProgressMs)

    fun tryAcquireDownload(): Boolean = downloadGate.compareAndSet(false, true)

    fun releaseDownload() { downloadGate.set(false) }

    fun errorCodeFor(reason: String): String {
        val value = reason.lowercase()
        return when {
            value in setOf("offline", "no_space", "server", "refused", "installer") -> value
            "unknownhost" in value || "offline" in value || "network is unreachable" in value ||
                "connectexception" in value || "sockettimeout" in value || "connection refused" in value -> "offline"
            "installer" in value || "packageinstaller" in value -> "installer"
            "no space" in value || "no_space" in value || "enospc" in value -> "no_space"
            "refus" in value || "signature" in value || "package" in value -> "refused"
            else -> "server"
        }
    }

    const val ABI_ARM64 = "arm64-v8a"
    const val ABI_ARMV7 = "armeabi-v7a"

    /** ut-docs#6551: bridge states the page (web/public/android-update.js) listens for. */
    const val STATE_NEEDS_PERMISSION = "needs_permission"
    const val STATE_PERMISSION_GRANTED = "permission_granted"
    const val ERROR_STILL_DENIED = "still_denied"

    const val NIGHT_UNSUPPORTED = "unsupported"
    const val NIGHT_NEEDS_REOPEN = "needs_reopen"
    const val NIGHT_NEEDS_INSTALL = "needs_install"
    const val NIGHT_READY = "ready"

    /** Status displayed for the native nightly installer. */
    fun nightUpdateState(sdkInt: Int, playBuild: Boolean, canReopen: Boolean, canInstall: Boolean): String =
        when {
            playBuild || sdkInt < 31 -> NIGHT_UNSUPPORTED
            !canReopen -> NIGHT_NEEDS_REOPEN
            !canInstall -> NIGHT_NEEDS_INSTALL
            else -> NIGHT_READY
        }

    /**
     * The Android pages for "Display over other apps", in the order to try:
     * (action, package URI or null). A device without the per-app page gets the list.
     */
    fun reopenScreens(packageName: String): List<Pair<String, String?>> =
        listOf(
            "android.settings.action.MANAGE_OVERLAY_PERMISSION" to "package:$packageName",
            "android.settings.action.MANAGE_OVERLAY_PERMISSION" to null,
        )

    /** ut-docs#9054: App info, where "Allow restricted settings" is, else the app list. */
    fun appInfoScreens(packageName: String): List<Pair<String, String?>> =
        listOf(
            "android.settings.APPLICATION_DETAILS_SETTINGS" to "package:$packageName",
            "android.settings.APPLICATION_SETTINGS" to null,
        )

    /** Pure gates for a user-authorized nightly install. */
    fun canNightInstall(sdkInt: Int, canRequestInstalls: Boolean, canReopen: Boolean): Boolean =
        sdkInt >= 31 && canRequestInstalls && canReopen

    /** Compare an APK versionCode with a release version; unknown formats preserve today's permissive behavior. */
    fun readyIsAtLeast(readyVersionCode: Long, version: String): Boolean {
        val parts = version.removePrefix("v").split('.')
        if (parts.size != 3 || parts.any { it.isEmpty() || it.any { ch -> !ch.isDigit() } }) return true
        val major = parts[0].toLongOrNull() ?: return true
        val minor = parts[1].toLongOrNull() ?: return true
        val patch = parts[2].toLongOrNull() ?: return true
        val base = major * 1_000_000L + minor * 1_000L + patch
        return readyVersionCode / 10L >= base
    }

    /** STATUS_PENDING_USER_ACTION is deliberately never a silent success. */
    fun shouldAbandonInstallStatus(status: Int, pendingUserAction: Int, success: Int): Boolean =
        status == pendingUserAction || status != success

    /** ut-docs#6551: the nightly download finished and passed the check; nothing is installing. */
    const val STATE_DOWNLOADED = "downloaded"

    /** With [STATE_DOWNLOADED]: not installed because a sale, order or payment is open. */
    const val ERROR_BUSY = "busy"

    /** ut-docs#6551: what to do once [checkUpdateApk] answered. A prefetch never installs. */
    fun afterCheck(
        verdict: ApkCheck,
        prefetch: Boolean,
    ): AfterCheck =
        when (verdict) {
            is ApkCheck.Refuse -> AfterCheck.CLEANUP
            is ApkCheck.Accept, ApkCheck.AcceptUnpinned -> if (prefetch) AfterCheck.KEEP_READY else AfterCheck.INSTALL
        }

    /**
     * ut-docs#6551: a verified prefetch is "ready" only while the file is still
     * that complete, newer APK (the saved versionCode and length match, and it
     * is newer than the running build).
     */
    fun prefetchReady(
        savedVersionCode: Long?,
        savedLength: Long?,
        fileLength: Long,
        installedVersionCode: Long,
    ): Boolean =
        savedVersionCode != null && canReuseDownloadedApk(fileLength, savedLength, savedVersionCode, installedVersionCode)

    /**
     * ut-docs#6551: [canRequestPackageInstalls] false means Android would
     * bounce the installer hand-off (or swallow it on some ROMs), so the
     * operator is told and sent to the settings screen instead of seeing a
     * silent no-op.
     */
    fun installPreflight(
        sdkInt: Int,
        canRequestPackageInstalls: () -> Boolean,
    ): InstallPreflight =
        // canRequestPackageInstalls() exists from API 26 (minSdk is 24): before
        // that the global "Unknown sources" switch applies and the installer
        // intent handles it, so proceed without calling the API.
        if (sdkInt < API_O || canRequestPackageInstalls()) InstallPreflight.PROCEED else InstallPreflight.NEEDS_PERMISSION

    /** Null when no permission screen was opened ([awaiting] false) or API < 26: nothing to report. */
    fun permissionResume(
        awaiting: Boolean,
        sdkInt: Int,
        canRequestPackageInstalls: () -> Boolean,
    ): PermissionResume? =
        when {
            !awaiting || sdkInt < API_O -> null
            canRequestPackageInstalls() -> PermissionResume.GRANTED
            else -> PermissionResume.STILL_DENIED
        }

    private const val API_O = 26

    /**
     * Which release APK this till downloads (ut-docs#1541).
     *
     * A per-ABI build always uses its own compile-time [ownUrl]. A universal
     * build moves to its device's own package, chosen from [perAbiUrls] — the
     * FIXED compile-time table (BuildConfig) — by [supportedAbis]`[0]`, the
     * device's primary ABI (`Build.SUPPORTED_ABIS`). Never from page input:
     * the bridge takes no argument. An ABI not in the table (an x86 emulator)
     * stays on the universal package rather than guessing.
     */
    fun updateApkUrl(
        isUniversal: Boolean,
        ownUrl: String,
        perAbiUrls: Map<String, String>,
        supportedAbis: List<String>,
    ): String {
        if (!isUniversal) return ownUrl
        val primary = supportedAbis.firstOrNull() ?: return ownUrl
        return perAbiUrls[primary] ?: ownUrl
    }

    enum class Verdict { OK, STALLED, TIMED_OUT }

    /**
     * ut-docs#4312: replaces the fixed 5-minute poll limit, which failed every
     * 150 MB download on ordinary shop Wi-Fi. A download fails only when its
     * byte count has not moved for [stallMs], or after [hardCapMs] in total
     * however it is moving.
     */
    class StallDetector(
        private val stallMs: Long,
        private val hardCapMs: Long,
        private val startMs: Long,
    ) {
        private var lastBytes = -1L
        private var lastProgressMs = startMs

        fun observe(
            bytes: Long,
            nowMs: Long,
        ): Verdict {
            if (nowMs - startMs >= hardCapMs) return Verdict.TIMED_OUT
            if (bytes > lastBytes) {
                // The first observation of a download that has already moved
                // counts as progress; one still at 0 bytes keeps the start time.
                if (lastBytes >= 0 || bytes > 0) lastProgressMs = nowMs
                lastBytes = bytes
            }
            return if (nowMs - lastProgressMs >= stallMs) Verdict.STALLED else Verdict.OK
        }
    }

    /**
     * ut-docs#4312: whether an APK already on disk can be installed instead of
     * downloading again. Every tap used to delete a finished 150 MB file and
     * start over. Reuse only a file that is provably the CURRENT release and
     * complete: its length equals [expectedLength] (from [expectedApkLength]:
     * the server's Content-Length, else the finished saved download's total;
     * null when neither is known), it parses as an
     * archive ([archiveVersionCode], null when it does not), and it is newer
     * than the running build.
     */
    fun canReuseDownloadedApk(
        fileLength: Long,
        expectedLength: Long?,
        archiveVersionCode: Long?,
        installedVersionCode: Long,
    ): Boolean {
        if (fileLength <= 0 || expectedLength == null || fileLength != expectedLength) return false
        return archiveVersionCode != null && archiveVersionCode > installedVersionCode
    }

    /**
     * ut-docs#4312: the length a complete APK must have, for
     * [canReuseDownloadedApk]. The server's Content-Length ([headLength]) wins
     * whenever HEAD answered — it is the CURRENT release. When HEAD failed
     * (offline, 429), fall back to DownloadManager's COLUMN_TOTAL_SIZE_BYTES
     * ([savedTotalBytes]) for the persisted download, but only if that
     * download finished ([savedSuccessful]); otherwise unknown (null), so a
     * complete file is not deleted and re-downloaded just because the size
     * check could not reach the server.
     */
    fun expectedApkLength(
        headLength: Long?,
        savedSuccessful: Boolean,
        savedTotalBytes: Long?,
    ): Long? {
        if (headLength != null) return headLength
        if (!savedSuccessful || savedTotalBytes == null || savedTotalBytes <= 0) return null
        return savedTotalBytes
    }

    /**
     * ut-docs#4312: the [StallDetector] start, on the monotonic clock
     * ([nowElapsedMs], `SystemClock.elapsedRealtime()`), for a download
     * enqueued at wall-clock [enqueuedWallMs] (persisted with its id). The
     * 60-minute hard cap counts from the enqueue, not from whichever Activity
     * is watching now. Wall clock for the persisted value because the
     * monotonic one restarts on reboot and DownloadManager downloads survive
     * it. Nothing persisted, or an enqueue time in the future (the clock was
     * set back), starts now.
     */
    fun detectorStartMs(
        nowElapsedMs: Long,
        nowWallMs: Long,
        enqueuedWallMs: Long?,
    ): Long {
        if (enqueuedWallMs == null || enqueuedWallMs > nowWallMs) return nowElapsedMs
        return nowElapsedMs - (nowWallMs - enqueuedWallMs)
    }

    /** ut-docs#5436: the pin set compiled into BuildConfig.APK_SIGNER_SHA256S ("" = dormant). */
    fun parsePinSet(raw: String): Set<String> =
        raw.split(',').map { it.trim().lowercase() }.filter { it.isNotEmpty() }.toSet()

    /** Lowercase hex SHA-256 of [der] (a certificate's DER bytes = Signature.toByteArray()). */
    fun sha256Hex(der: ByteArray): String =
        java.security.MessageDigest.getInstance("SHA-256").digest(der).joinToString("") { "%02x".format(it) }

    /**
     * ut-docs#5436 / ADR-0179: whether the APK about to go to the installer
     * may go. The first failing rule wins; its reason is logged and passed to
     * failUpdate. Package and version are checked even when dormant.
     * [signerHistory] (API 28+, single signer only) is the rotation lineage.
     */
    fun checkUpdateApk(
        archivePackage: String?,
        ownPackage: String,
        archiveVersionCode: Long?,
        installedVersionCode: Long,
        signerDigests: List<String>?,
        pins: Set<String>,
        signerHistory: List<String>? = null,
    ): ApkCheck {
        if (archivePackage == null) return ApkCheck.Refuse(RefuseClass.UNREADABLE_APK, "not a readable APK")
        if (archivePackage != ownPackage) return ApkCheck.Refuse(RefuseClass.WRONG_PACKAGE, "package $archivePackage, expected $ownPackage")
        if (archiveVersionCode == null || archiveVersionCode <= installedVersionCode) {
            return ApkCheck.Refuse(RefuseClass.NOT_NEWER, "versionCode $archiveVersionCode not newer than $installedVersionCode")
        }
        if (pins.isEmpty()) return ApkCheck.AcceptUnpinned
        if (signerDigests.isNullOrEmpty()) return ApkCheck.Refuse(RefuseClass.SIGNER_UNREADABLE, "signer unreadable")
        if (signerDigests.size > 1) return ApkCheck.Refuse(RefuseClass.MULTIPLE_SIGNERS, "multiple signers")
        val d = signerDigests[0].lowercase()
        if (d in pins) return ApkCheck.Accept(d)
        // API 28+ key rotation: the platform-verified proof-of-rotation lineage
        // (signingCertificateHistory) containing a pinned key means the pinned
        // key vouched for this signer. Only reached for a single signer.
        val ancestor = signerHistory?.map { it.lowercase() }?.firstOrNull { it in pins }
        if (ancestor != null) return ApkCheck.Accept(ancestor)
        return ApkCheck.Refuse(RefuseClass.SIGNER_NOT_PINNED, "signer $d not pinned")
    }

    /** Whole percent of [done] over [total], or null when the total is unknown. */
    fun percent(
        done: Long,
        total: Long,
    ): Int? {
        if (total <= 0) return null
        return ((done.coerceAtLeast(0) * 100) / total).coerceIn(0, 100).toInt()
    }

    /** True when progress moved into a new 10 % step (logged once per step). */
    fun crossedLogStep(
        previousPercent: Int,
        percent: Int,
    ): Boolean = percent / 10 > previousPercent / 10 || (previousPercent < 0 && percent >= 0)

    /**
     * The payload `window.utAndroidUpdate(...)` receives:
     * `{state, percent, error}`. Built by hand (org.json is a stub in JVM
     * unit tests); escapes everything a JS string literal cannot hold raw.
     */
    fun stateJson(
        state: String,
        percent: Int?,
        error: String?,
    ): String = """{"state":${jsonString(state)},"percent":${percent ?: "null"},"error":${error?.let { jsonString(it) } ?: "null"}}"""

    private fun jsonString(s: String): String {
        val b = StringBuilder("\"")
        for (c in s) {
            when {
                c == '"' -> b.append("\\\"")
                c == '\\' -> b.append("\\\\")
                c == '\n' -> b.append("\\n")
                c == '\r' -> b.append("\\r")
                c == '\t' -> b.append("\\t")
                c < ' ' || c == ' ' || c == ' ' -> b.append(String.format("\\u%04x", c.code))
                else -> b.append(c)
            }
        }
        return b.append('"').toString()
    }
}
