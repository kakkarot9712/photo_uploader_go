package dev.photovault.app.core.db

import androidx.room.Entity
import androidx.room.PrimaryKey

object UploadState {
    const val QUEUED = "QUEUED"
    const val PREPARING = "PREPARING"
    const val UPLOADING = "UPLOADING"
    const val VERIFYING = "VERIFYING"
    const val COMPLETED = "COMPLETED"
    const val FAILED = "FAILED"
    const val CANCELLED = "CANCELLED"

    val ACTIVE = setOf(PREPARING, UPLOADING, VERIFYING)
    val RETRYABLE = setOf(FAILED, CANCELLED)
    val TERMINAL = setOf(COMPLETED, FAILED, CANCELLED)
}

@Entity(tableName = "upload_queue")
data class UploadQueueEntity(
    @PrimaryKey val id: String,
    val contentUri: String,
    val filename: String,
    val mimeType: String,
    val size: Long,
    val folder: String = "",
    val hasCustomFolder: Boolean = false,
    val state: String = UploadState.QUEUED,
    val bytesUploaded: Long = 0L,
    val batchId: String? = null,
    val uploadId: String? = null,
    val objectKey: String? = null,
    val presignedUrl: String? = null,
    val presignedHeadersJson: String? = null,
    val expiresAt: String? = null,
    val error: String? = null,
    val gallerySyncError: String? = null,
    val createdAt: Long = System.currentTimeMillis(),
    val updatedAt: Long = System.currentTimeMillis(),
) {
    val progressFraction: Float
        get() = when {
            state == UploadState.COMPLETED -> 1f
            size <= 0L -> 0f
            else -> (bytesUploaded.toFloat() / size.toFloat()).coerceIn(0f, 1f)
        }
}
