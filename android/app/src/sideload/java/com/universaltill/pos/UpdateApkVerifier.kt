package com.universaltill.pos

import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.content.pm.PackageInfoCompat
import java.io.File
import java.security.MessageDigest

data class CheckedUpdateApk(val verdict: ApkCheck, val versionCode: Long?, val length: Long, val sha256: String?)

/** One signer/package/version check shared by the manager and night install paths. */
internal object UpdateApkVerifier {
    @Suppress("DEPRECATION")
    fun check(context: Context, apk: File, installedVersionCode: Long, pins: Set<String>): CheckedUpdateApk {
        var digest: String? = null
        return try {
            val md = MessageDigest.getInstance("SHA-256")
            apk.inputStream().buffered().use { input ->
                val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
                while (true) {
                    val n = input.read(buffer)
                    if (n < 0) break
                    md.update(buffer, 0, n)
                }
            }
            digest = md.digest().joinToString("") { "%02x".format(it) }
            val pm = context.packageManager
            val flags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                PackageManager.GET_SIGNING_CERTIFICATES or PackageManager.GET_SIGNATURES
            } else PackageManager.GET_SIGNATURES
            val info = pm.getPackageArchiveInfo(apk.path, flags)
            val version = info?.let { PackageInfoCompat.getLongVersionCode(it) }
            val signerDigests = info?.let {
                val sigs = (if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) it.signingInfo?.apkContentsSigners else null) ?: it.signatures
                sigs?.takeIf { entries -> entries.isNotEmpty() }?.map { entry -> UpdateLogic.sha256Hex(entry.toByteArray()) }
            }
            val history = if (info != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.P && info.signingInfo?.hasMultipleSigners() == false) {
                info.signingInfo?.signingCertificateHistory?.map { UpdateLogic.sha256Hex(it.toByteArray()) }
            } else null
            CheckedUpdateApk(
                UpdateLogic.checkUpdateApk(info?.packageName, context.packageName, version, installedVersionCode, signerDigests, pins, history),
                version,
                apk.length(),
                digest,
            )
        } catch (e: Exception) {
            CheckedUpdateApk(ApkCheck.Refuse(RefuseClass.CHECK_ERROR, "signer check failed: ${e.message}"), null, apk.length(), digest)
        }
    }
}
