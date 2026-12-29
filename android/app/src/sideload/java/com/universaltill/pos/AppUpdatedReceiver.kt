package com.universaltill.pos

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.Build
import android.provider.Settings
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import android.app.admin.DevicePolicyManager

/** Restarts the till when permitted and always leaves a notification to open it. */
class AppUpdatedReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val app = context.applicationContext
        val canReopen = Settings.canDrawOverlays(app) ||
            (app.getSystemService(Context.DEVICE_POLICY_SERVICE) as DevicePolicyManager).isDeviceOwnerApp(app.packageName)
        val launch = Intent(app, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(CHANNEL_ID, app.getString(R.string.update_installed_channel), NotificationManager.IMPORTANCE_HIGH)
            app.getSystemService(NotificationManager::class.java).createNotificationChannel(channel)
        }
        val tap = PendingIntent.getActivity(app, 0, launch, PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        val notification = NotificationCompat.Builder(app, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_till)
            .setContentTitle(app.getString(R.string.app_name))
            .setContentText(app.getString(R.string.update_installed_message))
            .setContentIntent(tap)
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .build()
        NotificationManagerCompat.from(app).notify(NOTIFICATION_ID, notification)
        // Post first: MainActivity cancels this notification during its start.
        if (canReopen) runCatching { app.startActivity(launch) }
            .onFailure { android.util.Log.w(NightInstaller.TAG, "update: could not reopen till", it) }
    }

    companion object {
        const val NOTIFICATION_ID = 7801
        private const val CHANNEL_ID = "update_installed"
    }
}
