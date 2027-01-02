package dev.photovault.app.debug

import dev.photovault.app.core.model.GalleryStatusSnapshot
import dev.photovault.app.core.model.ImmichQueuesSnapshot

data class DebugNotificationEvent(
    val title: String,
    val message: String,
)

/**
 * Pure state-transition detector converting polled gallery/Immich queue snapshots
 * into human-readable debug notification events.
 */
class ImmichDebugEventTracker {
    private var initialized = false
    private var prevSyncInProgress = false
    private var prevLastScanCompletedAt: String? = null
    private var prevLastError: String? = null
    private var prevLibActiveTotal = 0
    private var prevThumbActiveTotal = 0
    private var peakLibJobs = 0
    private var peakThumbJobs = 0

    fun onSnapshot(
        gallery: GalleryStatusSnapshot?,
        queues: ImmichQueuesSnapshot?,
    ): List<DebugNotificationEvent> {
        val events = mutableListOf<DebugNotificationEvent>()

        val syncNow = gallery?.syncInProgress == true
        val completedAt = gallery?.lastScanCompletedAt?.takeIf { it.isNotBlank() }
        val lastErr = gallery?.lastError?.takeIf { it.isNotBlank() }
        val libTotal = if (queues?.supported == true) queues.library.total else 0
        val thumbTotal = if (queues?.supported == true) queues.thumbnailGeneration.total else 0

        if (!initialized) {
            initialized = true
            prevSyncInProgress = syncNow
            prevLastScanCompletedAt = completedAt
            prevLastError = lastErr
            prevLibActiveTotal = libTotal
            prevThumbActiveTotal = thumbTotal
            peakLibJobs = libTotal
            peakThumbJobs = thumbTotal

            if (syncNow || libTotal > 0) {
                events.add(
                    DebugNotificationEvent(
                        title = "Library scan active",
                        message = if (libTotal > 0) {
                            "Library queue: ${queues?.library?.active ?: 0} active, ${queues?.library?.waiting ?: 0} waiting."
                        } else {
                            "Immich library scan is currently running."
                        },
                    ),
                )
            }
            if (thumbTotal > 0) {
                events.add(
                    DebugNotificationEvent(
                        title = "Thumbnail generation active",
                        message = "Thumbnail queue: ${queues?.thumbnailGeneration?.active ?: 0} active, ${queues?.thumbnailGeneration?.waiting ?: 0} waiting.",
                    ),
                )
            }
            return events
        }

        // 1. Library scan start/complete/error transitions
        val libStartedByQueue = prevLibActiveTotal == 0 && libTotal > 0
        val libStartedByWorker = !prevSyncInProgress && syncNow
        if (libStartedByQueue || libStartedByWorker) {
            peakLibJobs = maxOf(peakLibJobs, libTotal)
            events.add(
                DebugNotificationEvent(
                    title = "Library scan started",
                    message = if (libTotal > 0) {
                        "Library queue: ${queues?.library?.active ?: 0} active, ${queues?.library?.waiting ?: 0} waiting."
                    } else {
                        "Triggered Immich external library scan."
                    },
                ),
            )
        } else if (libTotal > peakLibJobs) {
            peakLibJobs = libTotal
        }

        val libFinishedByQueue = prevLibActiveTotal > 0 && libTotal == 0
        val libFinishedByWorker = completedAt != null && completedAt != prevLastScanCompletedAt
        if (libFinishedByQueue) {
            events.add(
                DebugNotificationEvent(
                    title = "Library scan completed",
                    message = "Immich library queue is idle (peak $peakLibJobs job(s)).",
                ),
            )
            peakLibJobs = 0
        } else if (libFinishedByWorker && libTotal == 0) {
            events.add(
                DebugNotificationEvent(
                    title = "Library scan requested",
                    message = "Backend finished triggering Immich external library scan.",
                ),
            )
        }

        if (lastErr != null && lastErr != prevLastError) {
            events.add(
                DebugNotificationEvent(
                    title = "Library scan error",
                    message = lastErr,
                ),
            )
        }

        // 2. Thumbnail generation start/complete transitions
        if (prevThumbActiveTotal == 0 && thumbTotal > 0) {
            peakThumbJobs = thumbTotal
            events.add(
                DebugNotificationEvent(
                    title = "Thumbnail generation started",
                    message = "Thumbnail queue: ${queues?.thumbnailGeneration?.active ?: 0} active, ${queues?.thumbnailGeneration?.waiting ?: 0} waiting.",
                ),
            )
        } else if (thumbTotal > peakThumbJobs) {
            peakThumbJobs = thumbTotal
        }

        if (prevThumbActiveTotal > 0 && thumbTotal == 0) {
            events.add(
                DebugNotificationEvent(
                    title = "Thumbnail generation completed",
                    message = "Thumbnail queue is idle (peak $peakThumbJobs job(s)).",
                ),
            )
            peakThumbJobs = 0
        }

        prevSyncInProgress = syncNow
        prevLastScanCompletedAt = completedAt
        prevLastError = lastErr
        prevLibActiveTotal = libTotal
        prevThumbActiveTotal = thumbTotal
        return events
    }

    fun reset() {
        initialized = false
        prevSyncInProgress = false
        prevLastScanCompletedAt = null
        prevLastError = null
        prevLibActiveTotal = 0
        prevThumbActiveTotal = 0
        peakLibJobs = 0
        peakThumbJobs = 0
    }
}
