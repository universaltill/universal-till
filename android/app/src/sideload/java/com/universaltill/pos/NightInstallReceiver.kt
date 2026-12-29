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
        when {
            UpdateLogic.shouldAbandonInstallStatus(status, PackageInstaller.STATUS_PENDING_USER_ACTION, PackageInstaller.STATUS_SUCCESS) &&
                status == PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                if (id >= 0) runCatching { installer.abandonSession(id) }
                Log.w(NightInstaller.TAG, "night install: installer requested user action; session abandoned, APK kept")
            }
            status == PackageInstaller.STATUS_SUCCESS -> Log.i(NightInstaller.TAG, "night install: session $id succeeded")
            UpdateLogic.shouldAbandonInstallStatus(status, PackageInstaller.STATUS_PENDING_USER_ACTION, PackageInstaller.STATUS_SUCCESS) -> {
                if (id >= 0) runCatching { installer.abandonSession(id) }
                Log.e(NightInstaller.TAG, "night install: session $id failed status=$status message=$message")
            }
            else -> Unit
        }
        context.getSharedPreferences("in_app_update", Context.MODE_PRIVATE).edit()
            .remove("night_session_id").remove("night_session_version_code").remove("night_session_length").apply()
    }
}
