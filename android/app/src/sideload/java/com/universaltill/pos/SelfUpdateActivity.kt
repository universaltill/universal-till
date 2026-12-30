package com.universaltill.pos

import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.util.Log
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.FileProvider
import androidx.core.content.pm.PackageInfoCompat
import java.io.File
import mobile.Mobile

/**
 * Sideload / website channel ONLY (ADR-0194 §2.4, ut-docs#6409): the in-app
 * APK update — download, signer-pin verification, hand-off to the system
 * package installer. This file lives in src/sideload, which the `play` flavor
 * does not compile, so a Google Play build carries none of it (no
 * REQUEST_INSTALL_PACKAGES, no updates FileProvider, no installer intent);
 * PlayBuildHasNoSelfUpdateTest enforces that. The play source set has a
 * same-named, inert [SelfUpdateActivity].
 *
 * Moved verbatim from MainActivity (ut-docs#1246, #4312, #4495, #5436, #6551).
 */
abstract class SelfUpdateActivity : AppCompatActivity() {
    /** Runs [js] in the till's WebView, if it exists yet. */
    protected abstract fun evaluatePageScript(js: String)

    protected abstract fun releaseKioskLock()

    protected abstract fun clearImmersiveMode()

    fun selfUpdateInstall() = runOnUiThread { downloadAndInstallUpdate() }

    /** ut-docs#6551: the nightly pre-download (Go scheduler, via [GoUpdateBridge]); never installs. */
    fun selfUpdatePrefetch() = runOnUiThread { downloadAndInstallUpdate(prefetch = true) }

    /**
     * ut-docs#6551: a verified prefetch is waiting. Runs on the JS binder
     * thread: preference reads and one file stat only, no parsing.
     */
    fun selfUpdateReady(): Boolean {
        val dest = File(filesDir, UPDATE_APK_NAME)
        val prefs = updatePrefs()
        return UpdateLogic.prefetchReady(
            prefs.getLong(UPDATE_PREF_READY_VC, -1L).takeIf { it >= 0 },
            prefs.getLong(UPDATE_PREF_READY_LEN, -1L).takeIf { it >= 0 },
            if (dest.isFile) dest.length() else 0L,
            installedVersionCode(),
        )
    }

    /** ut-docs#6551: the Go -> native half of the nightly prefetch (mobile.UpdateBridge). */
    private inner class GoUpdateBridge : mobile.UpdateBridge {
        override fun prefetchUpdate() { selfUpdatePrefetch() }
        override fun prepareNightInstall(version: String): Boolean = NightInstaller(applicationContext).prepareNightInstall(version)
        override fun commitNightInstall() = NightInstaller(applicationContext).commitNightInstall()
    }

    private val goUpdateBridge = GoUpdateBridge()

    fun selfUpdateCanInstall(): Boolean =
        UpdateLogic.installPreflight(Build.VERSION.SDK_INT) { packageManager.canRequestPackageInstalls() } ==
            InstallPreflight.PROCEED

    fun selfUpdateOpenPermission() = runOnUiThread { openInstallPermissionScreen() }

    fun selfUpdateNightUpdateState(): String = UpdateLogic.nightUpdateState(
        Build.VERSION.SDK_INT,
        false,
        NightInstaller.canReopen(this),
        selfUpdateCanInstall(),
    )

    fun selfUpdateOpenReopenSettings() = runOnUiThread { openSystemScreen(UpdateLogic.reopenScreens(packageName)) }

    fun selfUpdateOpenAppInfo() = runOnUiThread { openSystemScreen(UpdateLogic.appInfoScreens(packageName)) }

    protected fun selfUpdateOnCreate() {
        pruneStaleUpdateCopy()
        removeLegacyDownloadOnce()
        UpdateDownloader.addListener(updateDownloadListener)
        val download = UpdateDownloader.snapshot()
        if (download.running || (download.finished != null && updatePrefs().getString(UPDATE_PREF_MODE, null) == UPDATE_MODE_PREFETCH)) {
            updateDownloadListener(download)
        }
        androidx.core.app.NotificationManagerCompat.from(this).cancel(AppUpdatedReceiver.NOTIFICATION_ID)
        synchronized(bridgeLock) {
            registeredBridge = goUpdateBridge
            runCatching { Mobile.setUpdateBridge(goUpdateBridge) }
        }
    }

    protected fun selfUpdateOnPause() {
        // The process-wide downloader continues while the Activity is paused.
    }

    protected fun selfUpdateOnResume() {
        resumeUpdateWatch()
        // ut-docs#6551: back from the "install unknown apps" screen. Never
        // continues the install on its own: the page shows the install
        // button again and the operator taps it (one explicit tap before the
        // till restarts).
        UpdateLogic.permissionResume(updateAwaitingPermission, Build.VERSION.SDK_INT) { packageManager.canRequestPackageInstalls() }?.let {
            when (it) {
                PermissionResume.GRANTED -> {
                    updateAwaitingPermission = false
                    reportUpdate(UpdateLogic.STATE_PERMISSION_GRANTED, null, null)
                }
                PermissionResume.STILL_DENIED -> {
                    // Report once per visit to the system screen, so a later
                    // unrelated resume does not re-open the page's panel.
                    updateAwaitingPermission = false
                    reportUpdate(UpdateLogic.STATE_NEEDS_PERMISSION, null, UpdateLogic.ERROR_STILL_DENIED)
                }
            }
        }
        if (installDialogOpen) releaseInstallClaim() // back from Android's question: nothing was replaced
        // ut-docs#4495: back from Android's installer without an install.
        if (updateInstallerLaunched) {
            updateInstallerLaunched = false
            Log.i(TAG, "update: back from the package installer without an install")
            reportUpdate("closed", null, null)
        }
    }

    protected fun selfUpdateOnDestroy() {
        stopUpdatePoll()
        UpdateDownloader.removeListener(updateDownloadListener)
        runCatching {
            synchronized(bridgeLock) {
                if (registeredBridge === goUpdateBridge) {
                    registeredBridge = null
                    Mobile.setUpdateBridge(null)
                }
            }
        }
    }

    // ut-docs#4312: the in-app update's state (see downloadAndInstallUpdate).

    // ut-docs#5436: set while [verifyThenInstall] reads the APK's signer off
    // the UI thread (v2 verification reads the whole file).
    private var updateVerifyingApk = false

    /**
     * ut-docs#6551: a manager's tap arrived while a nightly prefetch was in
     * its size-check or verify phase; that phase then installs instead of
     * keeping the file ready. UI thread only; reset by each fresh attempt.
     */
    private var updateTapUpgradedPrefetch = false
    private var lastUpdateState: String? = null

    private val updateDownloadListener: (UpdateDownloader.Snapshot) -> Unit = { snapshot ->
        runOnUiThread {
            if (snapshot.running) {
                reportUpdate("downloading", UpdateLogic.percent(snapshot.bytes, snapshot.total ?: -1) ?: 0, null)
            } else if (snapshot.finished != null) {
                val isPrefetch = updatePrefs().getString(UPDATE_PREF_MODE, null) == UPDATE_MODE_PREFETCH
                reportUpdate("ready", 100, null)
                verifyThenInstall(snapshot.finished, isPrefetch)
            } else if (snapshot.error != null) {
                clearUpdateId()
                failUpdate(snapshot.error)
            }
        }
    }

    // ut-docs#4495: set when [launchPackageInstaller] hands the APK over.
    // Android's installer is a see-through dialog activity, so the page
    // behind it never goes hidden; the next [onResume] in this process means
    // it went away without replacing the app (an install kills this process),
    // and the page is told so it can offer to open it again.
    private var updateInstallerLaunched = false

    /**
     * The in-app update (ut-docs#1246, made reliable by ut-docs#4312).
     *
     * The process-wide downloader keeps one worker across Activity recreation,
     * reports progress to the page, resumes validated partial files, and
     * writes under [filesDir]. Before an installer handoff,
     * [verifyThenInstall] makes the ADR-0179 verified private copy.
     */
    internal fun downloadAndInstallUpdate(prefetch: Boolean = false) {
        if (!prefetch && UpdateLogic.installPreflight(Build.VERSION.SDK_INT) { packageManager.canRequestPackageInstalls() } == InstallPreflight.NEEDS_PERMISSION) {
            reportUpdate(UpdateLogic.STATE_NEEDS_PERMISSION, null, null)
            return
        }
        if (updateVerifyingApk) {
            if (!prefetch) {
                updateTapUpgradedPrefetch = true
                updatePrefs().edit().remove(UPDATE_PREF_MODE).apply()
            }
            lastUpdateState?.let(::pushUpdateState)
            return
        }
        if (!prefetch) {
            updateTapUpgradedPrefetch = true
            updatePrefs().edit().remove(UPDATE_PREF_MODE).apply()
        } else {
            updateTapUpgradedPrefetch = false
            updatePrefs().edit().putString(UPDATE_PREF_MODE, UPDATE_MODE_PREFETCH).apply()
        }
        updateInstallerLaunched = false
        dropOutdatedDownload()
        val snapshot = UpdateDownloader.start(applicationContext, updateApkUrl())
        when {
            snapshot.finished != null -> verifyThenInstall(snapshot.finished, prefetch)
            snapshot.running -> reportUpdate("downloading", UpdateLogic.percent(snapshot.bytes, snapshot.total ?: -1) ?: 0, null)
            snapshot.error != null -> failUpdate(snapshot.error)
        }
    }

    /** A file downloaded for an earlier release must not be installed when the page offers a newer one. */
    private fun dropOutdatedDownload() {
        val file = UpdateDownloader.snapshot().finished ?: return
        val newest = runCatching { Mobile.newestUpdateVersion() }.getOrDefault("")
        val downloaded = inspectArchive(file, false)?.versionCode ?: -1L
        if (newest.isNotEmpty() && !UpdateLogic.readyIsAtLeast(downloaded, newest)) UpdateDownloader.forgetFinished()
    }

    /** ut-docs#1541: this build's own package, or — on the universal build — the device ABI's. */
    private fun updateApkUrl(): String =
        UpdateLogic.updateApkUrl(
            BuildConfig.UPDATE_UNIVERSAL,
            BuildConfig.UPDATE_APK_URL,
            mapOf(
                UpdateLogic.ABI_ARM64 to BuildConfig.UPDATE_APK_URL_ARM64,
                UpdateLogic.ABI_ARMV7 to BuildConfig.UPDATE_APK_URL_ARMV7,
            ),
            Build.SUPPORTED_ABIS.toList(),
        )

    internal fun resumeUpdateWatch() {
        val snapshot = UpdateDownloader.snapshot()
        if (snapshot.running) reportUpdate("downloading", UpdateLogic.percent(snapshot.bytes, snapshot.total ?: -1) ?: 0, null)
    }

    internal fun stopUpdatePoll() = Unit

    private fun updatePrefs() = getSharedPreferences(UPDATE_PREFS, Context.MODE_PRIVATE)

    private fun clearUpdateId() = updatePrefs().edit()
        .remove(UPDATE_PREF_ID).remove(UPDATE_PREF_ENQUEUED_AT).remove(UPDATE_PREF_MODE)
        .remove(UPDATE_PREF_READY_VC).remove(UPDATE_PREF_READY_LEN).apply()

    private fun removeLegacyDownloadOnce() {
        val prefs = updatePrefs()
        if (prefs.getBoolean(UPDATE_PREF_LEGACY_CLEANED, false)) return
        val id = prefs.getLong(UPDATE_PREF_ID, -1L)
        if (id >= 0) runCatching { (getSystemService(Context.DOWNLOAD_SERVICE) as android.app.DownloadManager).remove(id) }
        runCatching { File(getExternalFilesDir(android.os.Environment.DIRECTORY_DOWNLOADS), UPDATE_APK_NAME).delete() }
        prefs.edit().putBoolean(UPDATE_PREF_LEGACY_CLEANED, true).remove(UPDATE_PREF_ID).remove(UPDATE_PREF_ENQUEUED_AT).apply()
    }

    private fun failUpdate(error: String) {
        Log.w(TAG, "update: failed: $error")
        reportUpdate("failed", null, UpdateLogic.errorCodeFor(error))
    }

    /** Tells the page (web/public/android-update.js) where the update is. */
    private fun reportUpdate(state: String, percent: Int?, error: String?) {
        val json = UpdateLogic.stateJson(state, percent, error)
        lastUpdateState = json
        pushUpdateState(json)
    }

    private fun pushUpdateState(json: String) {
        evaluatePageScript("window.utAndroidUpdate && window.utAndroidUpdate($json)")
    }

    /** What [inspectArchive] read from an APK file (ut-docs#5436). */
    private data class ArchiveFacts(
        val packageName: String,
        val versionCode: Long,
        val signerDigests: List<String>?,
        /** API 28+: digests in signingInfo.signingCertificateHistory (rotation lineage). */
        val signerHistory: List<String>? = null,
    )

    /**
     * Parses the APK at [apk]: package, versionCode and, when [withSigners],
     * the SHA-256 of each signing certificate (null when none could be read;
     * [UpdateLogic.checkUpdateApk] then fails closed). Null when the file does
     * not parse. [withSigners] reads and verifies the whole file, so call it
     * off the UI thread; the reuse size check wants only the versionCode.
     */
    @Suppress("DEPRECATION")
    private fun inspectArchive(
        apk: File,
        withSigners: Boolean,
    ): ArchiveFacts? =
        runCatching {
            val pm = packageManager
            val flags =
                when {
                    !withSigners -> 0
                    Build.VERSION.SDK_INT >= Build.VERSION_CODES.P ->
                        PackageManager.GET_SIGNING_CERTIFICATES or PackageManager.GET_SIGNATURES
                    else -> PackageManager.GET_SIGNATURES
                }
            val info = pm.getPackageArchiveInfo(apk.path, flags) ?: return@runCatching null
            val digests =
                if (!withSigners) {
                    null
                } else {
                    // API 28+: the CURRENT signer (apkContentsSigners), which is
                    // what the pin must contain under a v3 rotation. API 24-27,
                    // or an API 28 archive without signingInfo: legacy signatures.
                    val sigs =
                        (if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) info.signingInfo?.apkContentsSigners else null)
                            ?: info.signatures
                    sigs?.takeIf { it.isNotEmpty() }?.map { UpdateLogic.sha256Hex(it.toByteArray()) }
                }
            val history =
                if (withSigners && Build.VERSION.SDK_INT >= Build.VERSION_CODES.P && info.signingInfo?.hasMultipleSigners() == false) {
                    info.signingInfo?.signingCertificateHistory?.map { UpdateLogic.sha256Hex(it.toByteArray()) }
                } else {
                    null
                }
            ArchiveFacts(info.packageName, PackageInfoCompat.getLongVersionCode(info), digests, history)
        }.getOrNull()

    /**
     * ut-docs#5436 / ADR-0179: the only way to the installer. Checks off the
     * UI thread that the downloaded [apk] is this app's package, newer, and
     * signed by a pinned certificate ([UpdateLogic.checkUpdateApk]). On a
     * refusal the file is removed and the update
     * fails as `failed`; the kiosk lock, immersive mode and installer are
     * never touched ([launchPackageInstaller] is what releases them).
     */
    private fun verifyThenInstall(downloaded: File, prefetch: Boolean) {
        updateVerifyingApk = true
        Thread {
            var facts: ArchiveFacts? = null
            // TOCTOU (M1): other apps can write the external Download/ dir on
            // API 29 and below, so verify and install a private COPY.
            val apk = File(File(filesDir, UPDATE_COPY_DIR).apply { mkdirs() }, UPDATE_APK_NAME)
            val pins = UpdateLogic.parsePinSet(BuildConfig.APK_SIGNER_SHA256S)
            val verdict =
                try {
                    apk.delete()
                    downloaded.copyTo(apk, overwrite = true)
                    val checked = UpdateApkVerifier.check(this, apk, installedVersionCode(), pins)
                    facts = inspectArchive(apk, true)
                    checked.verdict
                } catch (e: Throwable) {
                    ApkCheck.Refuse(RefuseClass.CHECK_ERROR, "signer check failed: ${e.message}")
                }
            runOnUiThread {
                updateVerifyingApk = false
                val after = UpdateLogic.afterCheck(verdict, prefetch && !updateTapUpgradedPrefetch)
                if (after == AfterCheck.CLEANUP && verdict is ApkCheck.Refuse) {
                    // Cleanup runs even if the Activity is gone (L2).
                    Log.w(
                        TAG,
                        "update: refused: ${verdict.reason}; signers ${facts?.signerDigests}, history ${facts?.signerHistory}, pinned $pins, package ${facts?.packageName}",
                    )
                    apk.delete()
                    downloaded.delete()
                    clearUpdateId()
                    // ut-docs#5446: tell the fleet roster, class only (never
                    // verdict.reason: digests and foreign package names). Runs
                    // even if the Activity is gone, and a missing Go library
                    // must never break the refusal.
                    runCatching { Mobile.reportAndroidUpdateRefused(verdict.cls.wire) }
                        .onFailure { Log.w(TAG, "update: could not report refusal", it) }
                    if (!isDestroyed) failUpdate("refused: ${verdict.reason}")
                    return@runOnUiThread
                }
                // The check passed (pinned or dormant): resolve an earlier
                // refusal on the fleet roster, whether or not the Activity lives.
                runCatching { Mobile.reportAndroidUpdateAccepted() }
                    .onFailure { Log.w(TAG, "update: could not report acceptance", it) }
                if (after == AfterCheck.KEEP_READY) {
                    // ut-docs#6551: a nightly prefetch stops here. No installer,
                    // no kiosk release, no immersive change, no permission
                    // screen: the manager's tap re-copies and re-verifies this
                    // file (ADR-0179) before the installer.
                    keepReady(apk, downloaded, facts?.versionCode)
                    Log.i(TAG, "update: prefetched and verified versionCode ${facts?.versionCode}, waiting for a manager's tap")
                    if (!isDestroyed) reportUpdate(UpdateLogic.STATE_DOWNLOADED, 100, null)
                    return@runOnUiThread
                }
                if (isDestroyed) return@runOnUiThread
                when (verdict) {
                    is ApkCheck.Accept -> {
                        Log.i(TAG, "update: APK signer verified (${verdict.digest.take(12)}...)")
                        launchAcceptedUpdate(apk, downloaded, facts?.versionCode)
                    }
                    ApkCheck.AcceptUnpinned -> {
                        Log.i(TAG, "update: APK signer not pinned (no certificate digest compiled in)")
                        launchAcceptedUpdate(apk, downloaded, facts?.versionCode)
                    }
                    is ApkCheck.Refuse -> Unit // handled above
                }
            }
        }.apply {
            name = "update-signer-check"
            isDaemon = true
        }.start()
    }

    /**
     * The till kept selling while the file came down. With a sale, order or
     * payment open now, the file stays ready for a later tap.
     */
    private fun launchAcceptedUpdate(apk: File, downloaded: File, versionCode: Long?) {
        if (installDialogOpen) releaseInstallClaim() // a new tap: the earlier question is gone
        if (!runCatching { Mobile.claimUpdateInstall() }.getOrDefault(false)) {
            Log.i(TAG, "update: the till is busy, keeping the verified file for a later tap")
            keepReady(apk, downloaded, versionCode)
            reportUpdate(UpdateLogic.STATE_DOWNLOADED, 100, UpdateLogic.ERROR_BUSY)
            return
        }
        val night = NightInstaller(applicationContext)
        if (Build.VERSION.SDK_INT >= 31 && night.canNightInstall()) {
            releaseKioskLock()
            clearImmersiveMode()
            // The claim stays until Android replaces the app or NightInstallReceiver hears it did not.
            if (!night.installManual(apk)) {
                releaseInstallClaim()
                failUpdate("installer")
                return
            }
            updateInstallerLaunched = true
            reportUpdate("installing", 100, null)
        } else {
            // The claim stays while Android's question is open, so no order comes in behind it.
            installDialogOpen = true
            launchPackageInstaller(apk)
        }
    }

    /** Remembers the verified download for a later tap, which makes its own verified copy. */
    private fun keepReady(copy: File, downloaded: File, versionCode: Long?) {
        updatePrefs()
            .edit()
            .putLong(UPDATE_PREF_READY_VC, versionCode ?: -1L)
            .putLong(UPDATE_PREF_READY_LEN, downloaded.length())
            .remove(UPDATE_PREF_MODE)
            .apply()
        copy.delete()
    }

    /**
     * ut-docs#5436: the verified copy is only needed while the system
     * installer reads it. A copy older than a day (an abandoned or finished
     * install) is removed at start; a fresh one is kept because an Activity
     * recreated mid-install must not pull the file from under the installer.
     */
    internal fun pruneStaleUpdateCopy() {
        runCatching {
            val f = File(File(filesDir, UPDATE_COPY_DIR), UPDATE_APK_NAME)
            if (f.exists() && System.currentTimeMillis() - f.lastModified() > 24L * 3600 * 1000) f.delete()
        }
    }

    private fun installedVersionCode(): Long =
        runCatching {
            @Suppress("DEPRECATION")
            PackageInfoCompat.getLongVersionCode(packageManager.getPackageInfo(packageName, 0))
        }.getOrDefault(Long.MAX_VALUE) // unknown: never reuse a file blindly

    /** ut-docs#6551: set while the system permission screen is open, read by [onResume]. */
    private var updateAwaitingPermission = false

    internal fun openInstallPermissionScreen() {
        try {
            // Same reason as launchPackageInstaller: a pinned (lock-task) app
            // cannot start another app's activity.
            releaseKioskLock()
            clearImmersiveMode()
            val intent =
                Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:$packageName")).apply {
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
            updateAwaitingPermission = true
            startActivity(intent)
            Log.i(TAG, "update: opened the install-unknown-apps screen")
        } catch (e: Exception) {
            updateAwaitingPermission = false
            failUpdate("permission screen: ${e.message ?: "could not open"}")
        }
    }

    /** Opens the first of [screens] this device has; the switch itself is a person's to flip. */
    private fun openSystemScreen(screens: List<Pair<String, String?>>) {
        releaseKioskLock() // a pinned app cannot start another app's activity
        clearImmersiveMode()
        for ((action, uri) in screens) {
            val intent = Intent(action).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            if (uri != null) intent.data = Uri.parse(uri)
            try {
                startActivity(intent)
                return
            } catch (e: Exception) {
                Log.w(TAG, "update: could not open $action", e)
            }
        }
    }

    /**
     * Hands [apk] to the system installer via [FileProvider]. A `file://` URI
     * is rejected from API 24 (FileUriExposedException) — this app's own
     * minSdk — so the content:// grant is the only route.
     *
     * Only called after [verifyThenInstall] accepted the file (ut-docs#5436).
     */
    private fun launchPackageInstaller(apk: File) {
        try {
            // If the till is pinned in lock-task (kiosk) mode — after
            // ut-docs#1508 that means a genuine self-order pin the manager
            // carried into /settings, which onPageFinished deliberately
            // leaves engaged there (only the PIN-gated exitLockdown()
            // releases it); ordinary till use never pins at all — Android
            // silently REFUSES to start any non-allowlisted activity from a
            // pinned app: "Attempted Lock Task Mode violation
            // r=...packageinstaller/...InstallStart" in logcat, no dialog,
            // no exception. That is exactly what "I pressed Update and
            // nothing happened" looked like on a real tablet. This is only
            // reachable after POST /api/update/android-install authorised the
            // caller (manager session or PIN). Release defensively, the same
            // way KioskBridge.exitLockdown does for exit-to-OS — a no-op if
            // the pin was already off, which it is in the ordinary case.
            releaseKioskLock()
            clearImmersiveMode()
            val uri = FileProvider.getUriForFile(this, "$packageName.updates", apk)
            val intent =
                Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, APK_MIME)
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
            startActivity(intent)
            updateInstallerLaunched = true
            Log.i(TAG, "update: package installer launched for ${apk.name} (${apk.length()} bytes)")
            reportUpdate("installing", 100, null)
        } catch (e: Exception) {
            // Most likely ActivityNotFoundException, or "install unknown apps"
            // not yet granted. Surface it — the fallback is a retry or a
            // manual install, which the operator can only choose if they know
            // this failed.
            releaseInstallClaim()
            failUpdate("installer: ${e.message ?: "install failed"}")
        }
    }

    companion object {
        /** Android's own install question is on screen and the till holds the install claim for it. */
        @Volatile internal var installDialogOpen = false

        internal fun releaseInstallClaim() {
            installDialogOpen = false
            runCatching { Mobile.releaseUpdateInstall() }
        }

        @Volatile private var registeredBridge: mobile.UpdateBridge? = null
        private val bridgeLock = Any()
        private const val TAG = "MainActivity"

        // ut-docs#1246/#1541: the release APK's STABLE url is
        // BuildConfig.UPDATE_APK_URL, one per ABI flavor (app/build.gradle.kts)
        // — release.yml republishes those filenames on every release, so the
        // shell never resolves a version or calls the GitHub API. Compile-time
        // on purpose: installUpdate() takes no argument, so page content can
        // never redirect an install.
        private const val UPDATE_APK_NAME = "unitill-pos-update.apk"

        /** App-private (filesDir) dir holding the verified copy handed to the installer (res/xml/file_paths.xml). */
        private const val UPDATE_COPY_DIR = "updates"
        private const val APK_MIME = "application/vnd.android.package-archive"

        // ut-docs#4312: the old fixed limit (~5 minutes at 750ms) failed a
        // 150 MB download on ordinary shop Wi-Fi. Now: poll once a second,
        // fail only when no byte has arrived for 3 minutes, and give up after
        // an hour whatever happens.

        private const val UPDATE_PREFS = "in_app_update"
        private const val UPDATE_PREF_ID = "download_id"
        private const val UPDATE_PREF_ENQUEUED_AT = "download_enqueued_at_wall_ms"
        private const val UPDATE_PREF_LEGACY_CLEANED = "legacy_downloadmanager_cleaned"

        // ut-docs#6551: "prefetch" while a nightly download must not install on
        // finish (survives an Activity recreate); the verified-ready record.
        private const val UPDATE_PREF_MODE = "download_mode"
        private const val UPDATE_MODE_PREFETCH = "prefetch"
        private const val UPDATE_PREF_READY_VC = "ready_version_code"
        private const val UPDATE_PREF_READY_LEN = "ready_length"
    }
}
