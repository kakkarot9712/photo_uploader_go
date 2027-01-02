package dev.photovault.app.debug

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import dev.photovault.app.MainActivity
import dev.photovault.app.PhotoVaultApp
import dev.photovault.app.R
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.util.concurrent.atomic.AtomicInteger

/**
 * Lightweight foreground monitor service that runs ONLY while Debug Mode is toggled ON
 * and posts individual Android notifications for Immich library scan and thumbnail
 * generation start/completion events.
 */
class ImmichDebugMonitorService : Service() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var monitorJob: Job? = null
    private val tracker = ImmichDebugEventTracker()

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureChannels(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopMonitoring()
            return START_NOT_STICKY
        }

        val container = (application as PhotoVaultApp).container
        if (!container.preferences.settings.value.debugModeEnabled || !container.preferences.session.value.hasToken) {
            stopMonitoring()
            return START_NOT_STICKY
        }

        val statusNotification = buildMonitorNotification("Monitoring Immich library & thumbnail queues…")
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                MONITOR_NOTIFICATION_ID,
                statusNotification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC,
            )
        } else {
            startForeground(MONITOR_NOTIFICATION_ID, statusNotification)
        }

        if (monitorJob?.isActive != true) {
            tracker.reset()
            monitorJob = serviceScope.launch {
                while (isActive) {
                    if (!container.preferences.settings.value.debugModeEnabled ||
                        !container.preferences.session.value.hasToken
                    ) {
                        stopMonitoring()
                        break
                    }
                    val gallery = runCatching { container.apiClient.getGalleryStatus() }.getOrNull()
                    val queues = runCatching { container.apiClient.getImmichQueues() }.getOrNull()
                    if (gallery != null || queues != null) {
                        val events = tracker.onSnapshot(gallery, queues)
                        events.forEach { ev ->
                            postEventNotification(ev.title, ev.message)
                        }
                        val statusText = buildString {
                            if (queues?.supported == true) {
                                append("Library: ${queues.library.active}/${queues.library.waiting}")
                                append(" • Thumbs: ${queues.thumbnailGeneration.active}/${queues.thumbnailGeneration.waiting}")
                            } else if (gallery?.syncInProgress == true) {
                                append("Library scan running…")
                            } else {
                                append("Idle • watching for scans & thumbnails")
                            }
                        }
                        updateMonitorNotification(statusText)
                    }
                    delay(POLL_INTERVAL_MS)
                }
            }
        }
        return START_STICKY
    }

    override fun onDestroy() {
        monitorJob?.cancel()
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun stopMonitoring() {
        monitorJob?.cancel()
        monitorJob = null
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun canPostNotifications(): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            return ContextCompat.checkSelfPermission(
                this,
                Manifest.permission.POST_NOTIFICATIONS,
            ) == PackageManager.PERMISSION_GRANTED
        }
        return NotificationManagerCompat.from(this).areNotificationsEnabled()
    }

    private fun openAppIntent(): PendingIntent {
        val intent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        return PendingIntent.getActivity(
            this,
            0,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    private fun buildMonitorNotification(text: String) =
        NotificationCompat.Builder(this, CHANNEL_MONITOR)
            .setSmallIcon(R.drawable.ic_launcher_foreground)
            .setContentTitle("Debug Mode Active")
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .setContentIntent(openAppIntent())
            .build()

    private fun updateMonitorNotification(text: String) {
        if (!canPostNotifications()) return
        try {
            NotificationManagerCompat.from(this).notify(MONITOR_NOTIFICATION_ID, buildMonitorNotification(text))
        } catch (_: SecurityException) {
            // Permission revoked while running.
        }
    }

    private fun postEventNotification(title: String, message: String) {
        if (!canPostNotifications()) return
        val notification = NotificationCompat.Builder(this, CHANNEL_EVENTS)
            .setSmallIcon(R.drawable.ic_launcher_foreground)
            .setContentTitle(title)
            .setContentText(message)
            .setStyle(NotificationCompat.BigTextStyle().bigText(message))
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .setContentIntent(openAppIntent())
            .build()
        try {
            NotificationManagerCompat.from(this).notify(nextEventId.getAndIncrement(), notification)
        } catch (_: SecurityException) {
            // Permission revoked while running.
        }
    }

    companion object {
        const val CHANNEL_MONITOR = "immich_debug_monitor"
        const val CHANNEL_EVENTS = "immich_debug_events"
        private const val MONITOR_NOTIFICATION_ID = 4200
        private const val POLL_INTERVAL_MS = 5_000L
        private const val ACTION_STOP = "dev.photovault.app.debug.STOP"
        private val nextEventId = AtomicInteger(4201)

        fun ensureChannels(context: Context) {
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            val monitor = NotificationChannel(
                CHANNEL_MONITOR,
                "Immich Debug Monitor",
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                description = "Ongoing status notification while Debug Mode is enabled."
                setShowBadge(false)
            }
            val events = NotificationChannel(
                CHANNEL_EVENTS,
                "Immich Debug Events",
                NotificationManager.IMPORTANCE_DEFAULT,
            ).apply {
                description = "Alerts for each library scan and thumbnail generation start/completion."
            }
            nm.createNotificationChannel(monitor)
            nm.createNotificationChannel(events)
        }

        fun start(context: Context) {
            ensureChannels(context)
            val intent = Intent(context, ImmichDebugMonitorService::class.java)
            ContextCompat.startForegroundService(context, intent)
        }

        fun stop(context: Context) {
            val intent = Intent(context, ImmichDebugMonitorService::class.java).apply {
                action = ACTION_STOP
            }
            runCatching { context.stopService(intent) }
        }
    }
}
