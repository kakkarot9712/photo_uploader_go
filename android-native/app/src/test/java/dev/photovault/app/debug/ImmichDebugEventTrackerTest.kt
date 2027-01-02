package dev.photovault.app.debug

import dev.photovault.app.core.model.GalleryStatusSnapshot
import dev.photovault.app.core.model.ImmichQueuesSnapshot
import dev.photovault.app.core.model.QueueCounts
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ImmichDebugEventTrackerTest {
    @Test
    fun emitsLibraryAndThumbnailTransitions() {
        val tracker = ImmichDebugEventTracker()

        // Initial idle snapshot produces no alerts.
        val initEvents = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(syncInProgress = false),
            queues = ImmichQueuesSnapshot(supported = true),
        )
        assertTrue(initEvents.isEmpty())

        // Library scan starts.
        val libStart = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(syncInProgress = true),
            queues = ImmichQueuesSnapshot(
                supported = true,
                library = QueueCounts(active = 1, waiting = 2),
            ),
        )
        assertEquals(1, libStart.size)
        assertEquals("Library scan started", libStart[0].title)

        // Library finishes and thumbnail generation starts in the same tick.
        val swap = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(syncInProgress = false, lastScanCompletedAt = "2027-01-02T11:30:00Z"),
            queues = ImmichQueuesSnapshot(
                supported = true,
                library = QueueCounts(active = 0, waiting = 0),
                thumbnailGeneration = QueueCounts(active = 2, waiting = 8),
            ),
        )
        assertEquals(2, swap.size)
        assertEquals("Library scan completed", swap[0].title)
        assertTrue(swap[0].message.contains("peak 3"))
        assertEquals("Thumbnail generation started", swap[1].title)

        // Thumbnail queue grows then completes.
        val growing = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(syncInProgress = false, lastScanCompletedAt = "2027-01-02T11:30:00Z"),
            queues = ImmichQueuesSnapshot(
                supported = true,
                thumbnailGeneration = QueueCounts(active = 2, waiting = 10),
            ),
        )
        assertTrue(growing.isEmpty())

        val thumbDone = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(syncInProgress = false, lastScanCompletedAt = "2027-01-02T11:30:00Z"),
            queues = ImmichQueuesSnapshot(
                supported = true,
                thumbnailGeneration = QueueCounts(active = 0, waiting = 0),
            ),
        )
        assertEquals(1, thumbDone.size)
        assertEquals("Thumbnail generation completed", thumbDone[0].title)
        assertTrue(thumbDone[0].message.contains("peak 12"))

        // Error notification fires once per distinct error string.
        val errEvents = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(lastError = "immich timeout"),
            queues = ImmichQueuesSnapshot(supported = true),
        )
        assertEquals(1, errEvents.size)
        assertEquals("Library scan error", errEvents[0].title)

        val sameErr = tracker.onSnapshot(
            gallery = GalleryStatusSnapshot(lastError = "immich timeout"),
            queues = ImmichQueuesSnapshot(supported = true),
        )
        assertTrue(sameErr.isEmpty())
    }
}
