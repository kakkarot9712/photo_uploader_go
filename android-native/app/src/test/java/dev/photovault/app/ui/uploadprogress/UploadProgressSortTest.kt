package dev.photovault.app.ui.uploadprogress

import dev.photovault.app.core.db.UploadQueueEntity
import dev.photovault.app.core.db.UploadState
import org.junit.Assert.assertEquals
import org.junit.Test

class UploadProgressSortTest {

    private fun entity(
        id: String,
        state: String,
        createdAt: Long,
        updatedAt: Long,
    ) = UploadQueueEntity(
        id = id,
        contentUri = "content://media/$id",
        filename = "$id.jpg",
        mimeType = "image/jpeg",
        size = 1024L,
        state = state,
        createdAt = createdAt,
        updatedAt = updatedAt,
    )

    @Test
    fun sortOrdersInProgressThenQueuedThenFailedThenCompleted() {
        val items = listOf(
            entity("done-old", UploadState.COMPLETED, createdAt = 1L, updatedAt = 10L),
            entity("queued-2", UploadState.QUEUED, createdAt = 5L, updatedAt = 5L),
            entity("failed-1", UploadState.FAILED, createdAt = 2L, updatedAt = 20L),
            entity("preparing-1", UploadState.PREPARING, createdAt = 6L, updatedAt = 30L),
            entity("uploading-1", UploadState.UPLOADING, createdAt = 3L, updatedAt = 40L),
            entity("done-new", UploadState.COMPLETED, createdAt = 4L, updatedAt = 50L),
            entity("verifying-1", UploadState.VERIFYING, createdAt = 7L, updatedAt = 35L),
            entity("queued-1", UploadState.QUEUED, createdAt = 4L, updatedAt = 4L),
            entity("cancelled-1", UploadState.CANCELLED, createdAt = 8L, updatedAt = 15L),
        )

        val sorted = sortUploadQueueForProgress(items)
        assertEquals(
            listOf(
                "uploading-1",
                "verifying-1",
                "preparing-1",
                "queued-1",
                "queued-2",
                "failed-1",
                "cancelled-1",
                "done-new",
                "done-old",
            ),
            sorted.map { it.id },
        )

        val groups = groupUploadQueueForProgress(items)
        assertEquals(listOf("uploading-1", "verifying-1", "preparing-1"), groups.inProgress.map { it.id })
        assertEquals(listOf("queued-1", "queued-2"), groups.queued.map { it.id })
        assertEquals(listOf("failed-1", "cancelled-1"), groups.needsAttention.map { it.id })
        assertEquals(listOf("done-new", "done-old"), groups.completed.map { it.id })
    }
}
