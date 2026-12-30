package com.universaltill.pos

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.util.Log

/** Receives the explicit PackageInstaller result without ever launching its confirmation UI. */
class NightInstallReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val id = intent.getIntExtra(PackageInstaller.EXTRA_SESSION_ID, -1)
        val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
        val message = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE)
        val installer = context.packageManager.packageInstaller
        val manualSession = context.getSharedPreferences("in_app_update", Context.MODE_PRIVATE)
            .getInt(NightInstaller.MANUAL_SESSION, -1)
        val isManual = id >= 0 && id == manualSession
        // Android asks a person first: its dialog closes on a yes while the install still runs, so only
        // the final answer that comes here gives the claim back. Not replaced: the till sells again.
        val asking = isManual && status == PackageInstaller.STATUS_PENDING_USER_ACTION
        if (!asking && status != PackageInstaller.STATUS_SUCCESS) SelfUpdateActivity.releaseInstallClaim()
        when {
            UpdateLogic.shouldAbandonInstallStatus(status, PackageInstaller.STATUS_PENDING_USER_ACTION, PackageInstaller.STATUS_SUCCESS) &&
                status == PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                if (isManual) {
                    @Suppress("DEPRECATION")
                    val confirmation = intent.getParcelableExtra(Intent.EXTRA_INTENT) as? Intent
                    val shown = confirmation != null &&
                        runCatching { context.startActivity(confirmation.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }.isSuccess
                    if (!shown) {
                        SelfUpdateActivity.releaseInstallClaim()
                        Log.e(NightInstaller.TAG, "manual update: the installer's question could not be shown")
                    }
                } else {
                    if (id >= 0) runCatching { installer.abandonSession(id) }
                    Log.w(NightInstaller.TAG, "night install: installer requested user action; session abandoned, APK kept")
                }
            }
            status == PackageInstaller.STATUS_SUCCESS -> Log.i(NightInstaller.TAG, "night install: session $id succeeded")
            UpdateLogic.shouldAbandonInstallStatus(status, PackageInstaller.STATUS_PENDING_USER_ACTION, PackageInstaller.STATUS_SUCCESS) -> {
                if (id >= 0) runCatching { installer.abandonSession(id) }
                Log.e(NightInstaller.TAG, "night install: session $id failed status=$status message=$message")
            }
            else -> Unit
        }
        context.getSharedPreferences("in_app_update", Context.MODE_PRIVATE).edit()
            .remove("night_session_id").remove("night_session_version_code").remove("night_session_length")
            .remove(NightInstaller.MANUAL_SESSION).apply()
    }
}
