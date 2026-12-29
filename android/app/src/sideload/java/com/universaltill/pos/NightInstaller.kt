package com.universaltill.pos

import android.app.PendingIntent
import android.app.admin.DevicePolicyManager
import android.content.Context
import android.content.Intent
import android.os.Build
import android.provider.Settings
import android.util.Log
import androidx.core.content.pm.PackageInfoCompat
import mobile.Mobile
import java.io.File
import java.security.MessageDigest

/** Owns the verified PackageInstaller session used by the Go nightly scheduler. */
class NightInstaller(context: Context) {
    private val app = context.applicationContext
    private val prefs get() = app.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
    private val apk get() = File(app.filesDir, APK_NAME)

    fun canNightInstall(): Boolean {
        if (Build.VERSION.SDK_INT < 31) return false
        return UpdateLogic.canNightInstall(Build.VERSION.SDK_INT, app.packageManager.canRequestPackageInstalls(), canReopen(app))
    }

    fun prepareNightInstall(newestVersion: String): Boolean {
        if (!canNightInstall() || !selfUpdateReady()) return false
        synchronized(lock) {
            val file = apk
            val readyVersionCode = prefs.getLong(READY_VC, -1L)
            val length = prefs.getLong(READY_LEN, -1L)
            if (!UpdateLogic.readyIsAtLeast(readyVersionCode, newestVersion)) return false
            val savedSessionId = prefs.getInt(SESSION_ID, -1)
            if (prefs.getLong(SESSION_VC, -1L) == readyVersionCode && prefs.getLong(SESSION_LEN, -1L) == length &&
                savedSessionId >= 0 && app.packageManager.packageInstaller.getSessionInfo(savedSessionId) != null) return true
            if (workerRunning) return false
            prefs.edit().remove(SESSION_ID).remove(SESSION_VC).remove(SESSION_LEN).apply()
            workerRunning = true
            Thread({
                try { prepareSession(file, readyVersionCode, length) }
                finally { synchronized(lock) { workerRunning = false } }
            }, "night-install-prepare").apply { isDaemon = true }.start()
        }
        return false
    }

    fun commitNightInstall() {
        check(canNightInstall()) { "night install is no longer allowed" }
        val sessionId = prefs.getInt(SESSION_ID, -1)
        check(sessionId >= 0) { "night install session is not prepared" }
        val intent = Intent(app, NightInstallReceiver::class.java).setPackage(app.packageName)
        val callback = PendingIntent.getBroadcast(app, sessionId, intent, PendingIntent.FLAG_MUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        app.packageManager.packageInstaller.openSession(sessionId).use { it.commit(callback.intentSender) }
        Log.i(TAG, "night install: committed session $sessionId")
    }

    /** Manual Android 12+ handoff through the same PackageInstaller session path as night install. */
    fun installManual(file: File): Boolean {
        if (!canNightInstall() || !file.isFile) return false
        var id = -1
        try {
            val checked = UpdateApkVerifier.check(app, file, installedVersionCode(), UpdateLogic.parsePinSet(BuildConfig.APK_SIGNER_SHA256S))
            if (checked.verdict is ApkCheck.Refuse) {
                runCatching { Mobile.reportAndroidUpdateRefused(checked.verdict.cls.wire) }
                return false
            }
            if (checked.length != file.length()) return false
            val installer = app.packageManager.packageInstaller
            val params = android.content.pm.PackageInstaller.SessionParams(android.content.pm.PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
                setAppPackageName(app.packageName)
                setSize(file.length())
                setRequireUserAction(android.content.pm.PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED)
            }
            id = installer.createSession(params)
            installer.openSession(id).use { session ->
                file.inputStream().buffered().use { input ->
                    session.openWrite(APK_NAME, 0, file.length()).use { output ->
                        val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
                        while (true) {
                            val n = input.read(buffer)
                            if (n < 0) break
                            output.write(buffer, 0, n)
                        }
                        session.fsync(output)
                    }
                }
                val callbackIntent = Intent(app, NightInstallReceiver::class.java).setPackage(app.packageName)
                    .putExtra(EXTRA_MANUAL_SESSION, id)
                val callback = PendingIntent.getBroadcast(app, id, callbackIntent, PendingIntent.FLAG_MUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
                prefs.edit().putInt(MANUAL_SESSION, id).apply()
                session.commit(callback.intentSender)
            }
            Log.i(TAG, "manual update: committed PackageInstaller session $id")
            return true
        } catch (e: Exception) {
            if (id >= 0) runCatching { app.packageManager.packageInstaller.abandonSession(id) }
            prefs.edit().remove(MANUAL_SESSION).apply()
            Log.e(TAG, "manual update: could not commit PackageInstaller session", e)
            return false
        }
    }

    private fun selfUpdateReady(): Boolean {
        val f = apk
        val version = prefs.getLong(READY_VC, -1L).takeIf { it >= 0 }
        val length = prefs.getLong(READY_LEN, -1L).takeIf { it >= 0 }
        val installed = runCatching {
            @Suppress("DEPRECATION")
            PackageInfoCompat.getLongVersionCode(app.packageManager.getPackageInfo(app.packageName, 0))
        }.getOrDefault(Long.MAX_VALUE)
        return UpdateLogic.prefetchReady(version, length, if (f.isFile) f.length() else 0L, installed)
    }

    private fun prepareSession(file: File, version: Long, length: Long) {
        var sessionId = -1
        try {
            val pins = UpdateLogic.parsePinSet(BuildConfig.APK_SIGNER_SHA256S)
            val checked = UpdateApkVerifier.check(app, file, installedVersionCode(), pins)
            when (val verdict = checked.verdict) {
                is ApkCheck.Refuse -> {
                    cleanupRefusal(file, verdict)
                    return
                }
                else -> Unit
            }
            runCatching { Mobile.reportAndroidUpdateAccepted() }
                .onFailure { Log.w(TAG, "update: could not report acceptance", it) }
            if (checked.versionCode != version || checked.length != length || checked.sha256 == null) {
                throw IllegalStateException("ready APK changed before verification")
            }
            val installer = app.packageManager.packageInstaller
            installer.mySessions.forEach { runCatching { installer.abandonSession(it.sessionId) } }
            val params = android.content.pm.PackageInstaller.SessionParams(android.content.pm.PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
                setAppPackageName(app.packageName)
                setSize(length)
                setRequireUserAction(android.content.pm.PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED)
            }
            sessionId = installer.createSession(params)
            val copiedDigest = MessageDigest.getInstance("SHA-256")
            installer.openSession(sessionId).use { session ->
                file.inputStream().buffered().use { input ->
                    session.openWrite(APK_NAME, 0, length).use { output ->
                        val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
                        while (true) {
                            val n = input.read(buffer)
                            if (n < 0) break
                            copiedDigest.update(buffer, 0, n)
                            output.write(buffer, 0, n)
                        }
                        session.fsync(output)
                    }
                }
            }
            val copiedSha = copiedDigest.digest().joinToString("") { "%02x".format(it) }
            check(copiedSha == checked.sha256) { "APK changed while copying into install session" }
            prefs.edit().putInt(SESSION_ID, sessionId).putLong(SESSION_VC, version).putLong(SESSION_LEN, length).apply()
            Log.i(TAG, "night install: prepared session $sessionId for versionCode $version ($length bytes)")
        } catch (e: Exception) {
            if (sessionId >= 0) runCatching { app.packageManager.packageInstaller.abandonSession(sessionId) }
            prefs.edit().remove(SESSION_ID).remove(SESSION_VC).remove(SESSION_LEN).apply()
            Log.e(TAG, "night install: could not prepare session", e)
        }
    }

    private fun cleanupRefusal(file: File, verdict: ApkCheck.Refuse) {
        Log.w(TAG, "update: refused: ${verdict.reason}")
        file.delete()
        File(File(app.filesDir, "updates"), APK_NAME).delete()
        clearUpdateState()
        runCatching { Mobile.reportAndroidUpdateRefused(verdict.cls.wire) }
            .onFailure { Log.w(TAG, "update: could not report refusal", it) }
    }

    private fun clearUpdateState() = prefs.edit()
        .remove(DOWNLOAD_ID).remove("download_enqueued_at_wall_ms").remove("download_mode")
        .remove(READY_VC).remove(READY_LEN).remove(SESSION_ID).remove(SESSION_VC).remove(SESSION_LEN).apply()

    private fun installedVersionCode(): Long = runCatching {
        @Suppress("DEPRECATION")
        PackageInfoCompat.getLongVersionCode(app.packageManager.getPackageInfo(app.packageName, 0))
    }.getOrDefault(Long.MAX_VALUE)

    companion object {
        /** Whether Android lets the app open its own screen again after it was replaced. */
        fun canReopen(context: Context): Boolean =
            Settings.canDrawOverlays(context) ||
                (context.getSystemService(Context.DEVICE_POLICY_SERVICE) as? DevicePolicyManager)
                    ?.isDeviceOwnerApp(context.packageName) == true

        internal const val TAG = "MainActivity"
        private const val PREFS = "in_app_update"
        private const val APK_NAME = "unitill-pos-update.apk"
        private const val DOWNLOAD_ID = "download_id"
        private const val READY_VC = "ready_version_code"
        private const val READY_LEN = "ready_length"
        private const val SESSION_ID = "night_session_id"
        private const val SESSION_VC = "night_session_version_code"
        private const val SESSION_LEN = "night_session_length"
        internal const val MANUAL_SESSION = "manual_session_id"
        internal const val EXTRA_MANUAL_SESSION = "manual_session_id"
        private val lock = Any()
        private var workerRunning = false
    }
}
