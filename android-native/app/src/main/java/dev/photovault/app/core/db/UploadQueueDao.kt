package dev.photovault.app.core.db

import androidx.room.Dao
import androidx.room.Insert
import androidx.room.OnConflictStrategy
import androidx.room.Query
import kotlinx.coroutines.flow.Flow

@Dao
interface UploadQueueDao {
    @Query("SELECT * FROM upload_queue ORDER BY createdAt DESC, id ASC")
    fun observeAll(): Flow<List<UploadQueueEntity>>

    @Query("SELECT * FROM upload_queue ORDER BY createdAt ASC, id ASC")
    suspend fun getAllSnapshot(): List<UploadQueueEntity>

    @Query("SELECT * FROM upload_queue WHERE id = :id LIMIT 1")
    suspend fun getById(id: String): UploadQueueEntity?

    @Query("SELECT * FROM upload_queue WHERE state IN (:states) ORDER BY createdAt ASC, id ASC")
    suspend fun getByStates(states: List<String>): List<UploadQueueEntity>

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun insertAll(items: List<UploadQueueEntity>)

    @Query("UPDATE upload_queue SET folder = :folder, hasCustomFolder = :hasCustom, updatedAt = :updatedAt WHERE id = :id AND state IN ('QUEUED', 'FAILED', 'CANCELLED')")
    suspend fun updateItemFolder(id: String, folder: String, hasCustom: Boolean, updatedAt: Long)

    @Query("UPDATE upload_queue SET folder = :folder, updatedAt = :updatedAt WHERE hasCustomFolder = 0 AND state = 'QUEUED' AND folder != :folder")
    suspend fun applyDefaultFolder(folder: String, updatedAt: Long): Int

    @Query("UPDATE upload_queue SET state = :state, bytesUploaded = :bytesUploaded, error = :error, updatedAt = :updatedAt WHERE id = :id")
    suspend fun updateStateAndProgress(id: String, state: String, bytesUploaded: Long, error: String?, updatedAt: Long)

    @Query("UPDATE upload_queue SET bytesUploaded = :bytesUploaded, updatedAt = :updatedAt WHERE id = :id")
    suspend fun updateProgress(id: String, bytesUploaded: Long, updatedAt: Long)

    @Query(
        """
        UPDATE upload_queue
        SET batchId = :batchId,
            uploadId = :uploadId,
            objectKey = :objectKey,
            presignedUrl = :presignedUrl,
            presignedHeadersJson = :presignedHeadersJson,
            expiresAt = :expiresAt,
            state = :state,
            error = NULL,
            updatedAt = :updatedAt
        WHERE id = :id
        """,
    )
    suspend fun assignPresigned(
        id: String,
        batchId: String,
        uploadId: String,
        objectKey: String,
        presignedUrl: String,
        presignedHeadersJson: String,
        expiresAt: String,
        state: String,
        updatedAt: Long,
    )

    @Query(
        """
        UPDATE upload_queue
        SET state = :state,
            bytesUploaded = CASE WHEN :state = 'COMPLETED' THEN size ELSE bytesUploaded END,
            error = :error,
            gallerySyncError = :gallerySyncError,
            presignedUrl = NULL,
            presignedHeadersJson = NULL,
            updatedAt = :updatedAt
        WHERE id = :id
        """,
    )
    suspend fun markVerificationResult(
        id: String,
        state: String,
        error: String?,
        gallerySyncError: String?,
        updatedAt: Long,
    )

    @Query("UPDATE upload_queue SET state = 'QUEUED', bytesUploaded = 0, error = NULL, updatedAt = :updatedAt WHERE id = :id")
    suspend fun resetForRetry(id: String, updatedAt: Long)

    @Query("UPDATE upload_queue SET state = 'QUEUED', bytesUploaded = 0, error = NULL, updatedAt = :updatedAt WHERE state IN ('FAILED', 'CANCELLED')")
    suspend fun resetAllRetryable(updatedAt: Long)

    @Query("UPDATE upload_queue SET state = 'CANCELLED', error = 'Cancelled by user.', presignedUrl = NULL, presignedHeadersJson = NULL, updatedAt = :updatedAt WHERE id = :id AND state IN ('QUEUED', 'PREPARING', 'UPLOADING')")
    suspend fun cancelItem(id: String, updatedAt: Long)

    @Query("UPDATE upload_queue SET state = 'CANCELLED', error = 'Cancelled by user.', presignedUrl = NULL, presignedHeadersJson = NULL, updatedAt = :updatedAt WHERE state IN ('QUEUED', 'PREPARING', 'UPLOADING')")
    suspend fun cancelAllActive(updatedAt: Long)

    @Query("UPDATE upload_queue SET state = 'QUEUED', error = NULL, updatedAt = :updatedAt WHERE state IN ('PREPARING', 'UPLOADING', 'VERIFYING')")
    suspend fun resetStuckActiveToQueued(updatedAt: Long)

    @Query("DELETE FROM upload_queue WHERE id = :id")
    suspend fun deleteById(id: String)

    @Query("DELETE FROM upload_queue WHERE state = 'COMPLETED'")
    suspend fun deleteCompleted()

    @Query("DELETE FROM upload_queue WHERE state IN ('COMPLETED', 'FAILED', 'CANCELLED')")
    suspend fun deleteFinished()

    @Query("DELETE FROM upload_queue")
    suspend fun clearAll()
}
