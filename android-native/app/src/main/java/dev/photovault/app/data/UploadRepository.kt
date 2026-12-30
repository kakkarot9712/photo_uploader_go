package dev.photovault.app.data

import dev.photovault.app.core.db.UploadQueueDao
import dev.photovault.app.core.db.UploadQueueEntity
import dev.photovault.app.core.db.UploadState
import dev.photovault.app.core.model.AppMetaResponse
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.core.storage.SessionPreferences
import kotlinx.coroutines.flow.Flow
import java.util.UUID

data class SelectedLocalPhoto(
    val contentUri: String,
    val filename: String,
    val mimeType: String,
    val size: Long,
)

class UploadRepository(
    private val dao: UploadQueueDao,
    private val preferences: SessionPreferences,
) {
    val queue: Flow<List<UploadQueueEntity>> = dao.observeAll()

    suspend fun enqueueSelected(
        selected: List<SelectedLocalPhoto>,
        defaultFolder: String,
        meta: AppMetaResponse? = null,
    ): Int {
        if (selected.isEmpty()) return 0
        val normalizedFolder = UploadPolicy.normalizeFolderPrefix(defaultFolder).getOrDefault("")
        val now = System.currentTimeMillis()
        val existingActiveUris = dao.getByStates(
            listOf(
                UploadState.QUEUED,
                UploadState.PREPARING,
                UploadState.UPLOADING,
                UploadState.VERIFYING,
            ),
        ).mapTo(HashSet()) { it.contentUri }

        val entities = ArrayList<UploadQueueEntity>(selected.size)
        for (item in selected) {
            if (!existingActiveUris.add(item.contentUri)) continue
            val validation = UploadPolicy.validatePhotoFile(
                filename = item.filename,
                size = item.size,
                reportedMime = item.mimeType,
                meta = meta,
            )
            entities.add(
                UploadQueueEntity(
                    id = UUID.randomUUID().toString(),
                    contentUri = item.contentUri,
                    filename = item.filename,
                    mimeType = validation.contentType.ifBlank { item.mimeType },
                    size = item.size,
                    folder = normalizedFolder,
                    hasCustomFolder = false,
                    state = if (validation.valid) UploadState.QUEUED else UploadState.FAILED,
                    error = if (validation.valid) null else validation.error,
                    createdAt = now,
                    updatedAt = now,
                ),
            )
        }

        if (entities.isNotEmpty()) {
            dao.insertAll(entities)
        }
        return entities.size
    }

    suspend fun setDefaultFolder(rawFolder: String): Result<String> {
        val normalized = UploadPolicy.normalizeFolderPrefix(rawFolder).getOrElse {
            return Result.failure(it)
        }
        preferences.setDefaultUploadFolder(normalized)
        return Result.success(normalized)
    }

    suspend fun applyFolderToQueued(rawFolder: String): Result<Int> {
        val normalized = UploadPolicy.normalizeFolderPrefix(rawFolder).getOrElse {
            return Result.failure(it)
        }
        val updated = dao.applyDefaultFolder(normalized, System.currentTimeMillis())
        return Result.success(updated)
    }

    suspend fun setItemFolder(id: String, rawFolder: String?): Result<Unit> = runCatching {
        val now = System.currentTimeMillis()
        if (rawFolder == null) {
            val defaultFolder = UploadPolicy.normalizeFolderPrefix(
                preferences.settings.value.defaultUploadFolder,
            ).getOrDefault("")
            dao.updateItemFolder(id, defaultFolder, hasCustom = false, updatedAt = now)
        } else {
            val normalized = UploadPolicy.normalizeFolderPrefix(rawFolder).getOrThrow()
            dao.updateItemFolder(id, normalized, hasCustom = true, updatedAt = now)
        }
    }

    suspend fun retryItem(id: String) {
        dao.resetForRetry(id, System.currentTimeMillis())
    }

    suspend fun retryAllFailed() {
        dao.resetAllRetryable(System.currentTimeMillis())
    }

    suspend fun cancelItem(id: String) {
        dao.cancelItem(id, System.currentTimeMillis())
    }

    suspend fun cancelAll() {
        dao.cancelAllActive(System.currentTimeMillis())
    }

    suspend fun removeItem(id: String) {
        dao.deleteById(id)
    }

    suspend fun clearCompleted() {
        dao.deleteCompleted()
    }

    suspend fun clearFinished() {
        dao.deleteFinished()
    }

    suspend fun clearAll() {
        dao.clearAll()
    }
}
