package dev.photovault.app.work

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.Uri
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.work.CoroutineWorker
import androidx.work.ForegroundInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import dev.photovault.app.MainActivity
import dev.photovault.app.PhotoVaultApp
import dev.photovault.app.R
import dev.photovault.app.core.db.UploadQueueEntity
import dev.photovault.app.core.db.UploadState
import dev.photovault.app.core.model.CreateFileRequest
import dev.photovault.app.core.model.PresignedFile
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.core.network.ApiException
import dev.photovault.app.media.OriginalStreamBody
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import okhttp3.Request
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger

class UploadWorker(
    appContext: Context,
    params: WorkerParameters,
) : CoroutineWorker(appContext, params) {

    private val json = Json { ignoreUnknownKeys = true }

    override suspend fun doWork(): Result {
        val container = (applicationContext as PhotoVaultApp).container
        val dao = container.database.uploadQueueDao()
        val api = container.apiClient
        val prefs = container.preferences

        prefs.ensureLoaded()
        if (!prefs.session.value.hasToken || prefs.settings.value.serverBaseUrl.isBlank()) {
            return Result.failure()
        }

        // Reset any items left in active state from an unexpected process kill.
        dao.resetStuckActiveToQueued(System.currentTimeMillis())

        val queued = dao.getByStates(listOf(UploadState.QUEUED))
        if (queued.isEmpty()) {
            return Result.success()
        }

        val meta = container.metaRepository.refresh().getOrNull() ?: container.metaRepository.meta.value
        val useLocalStaging = meta?.localStagingEnabled == true
        val maxBatchSize = (meta?.maxBatchSize ?: UploadPolicy.DEFAULT_MAX_BATCH_SIZE).coerceIn(1, 200)
        val userConcurrency = prefs.settings.value.uploadConcurrency.coerceIn(1, 8)
        val totalCount = queued.size
        val doneCount = AtomicInteger(0)

        setForegroundSafely(createForegroundInfo(0, totalCount, "Preparing $totalCount photo(s)…"))

        // Pre-validate against live server limits so a single invalid/oversized file
        // fails individually instead of aborting the rest of its upload batch.
        val validQueued = ArrayList<UploadQueueEntity>(queued.size)
        for (item in queued) {
            val validation = UploadPolicy.validatePhotoFile(
                filename = item.filename,
                size = item.size,
                reportedMime = item.mimeType,
                meta = meta,
            )
            if (validation.valid) {
                validQueued.add(item)
            } else {
                dao.updateStateAndProgress(
                    item.id,
                    UploadState.FAILED,
                    0L,
                    validation.error ?: "File failed upload validation.",
                    System.currentTimeMillis(),
                )
                doneCount.incrementAndGet()
            }
        }
        if (validQueued.isEmpty()) {
            return Result.success()
        }

        var anyNetworkFailure = false

        try {
            val chunks = validQueued.chunked(maxBatchSize)
            for (initialChunk in chunks) {
                if (isStopped) throw CancellationException("Worker stopped")

                var chunk = initialChunk
                val now = System.currentTimeMillis()
                chunk.forEach { item ->
                    dao.updateStateAndProgress(item.id, UploadState.PREPARING, 0L, null, now)
                }

                val batchResult = createBatchSkippingInvalidItems(
                    api = api,
                    dao = dao,
                    initialChunk = chunk,
                    useLocalStaging = useLocalStaging,
                    doneCount = doneCount,
                )
                val createdBatch = when (batchResult) {
                    is BatchCreateResult.Unauthorized -> return Result.failure()
                    is BatchCreateResult.Failed -> {
                        if (batchResult.isNetworkError) anyNetworkFailure = true
                        continue
                    }
                    is BatchCreateResult.Empty -> continue
                    is BatchCreateResult.Success -> {
                        chunk = batchResult.remainingItems
                        batchResult.response
                    }
                }

                val batchMode = createdBatch.uploadMode
                    ?: if (useLocalStaging) "local" else "remote"
                val batchConcurrency = if (batchMode == "local") {
                    val serverCap = meta?.localStagingMaxConcurrent?.takeIf { it > 0 } ?: DEFAULT_LOCAL_STAGING_CONCURRENCY
                    userConcurrency.coerceAtMost(serverCap).coerceAtLeast(1)
                } else {
                    userConcurrency
                }
                val itemById = HashMap<String, UploadQueueEntity>(chunk.size)
                val presignedByItemId = HashMap<String, PresignedFile>(chunk.size)
                val isLocalByItemId = HashMap<String, Boolean>(chunk.size)
                val skippedItems = mutableListOf<UploadQueueEntity>()
                chunk.zip(createdBatch.files).forEach { (item, presigned) ->
                    if (presigned.skipped) {
                        val completedSoFar = doneCount.incrementAndGet()
                        dao.updateProgress(item.id, item.size, System.currentTimeMillis())
                        dao.markVerificationResult(
                            id = item.id,
                            state = UploadState.COMPLETED,
                            error = null,
                            gallerySyncError = null,
                            updatedAt = System.currentTimeMillis(),
                        )
                        skippedItems.add(item)
                        setForegroundSafely(
                            createForegroundInfo(
                                completedSoFar,
                                totalCount,
                                "Skipped duplicate ($completedSoFar/$totalCount)",
                            ),
                        )
                        return@forEach
                    }
                    val isLocalItem = batchMode == "local" || presigned.uploadMode == "local"
                    val targetUrl = if (isLocalItem) presigned.localUploadUrl.orEmpty() else presigned.uploadUrl
                    val headersJson = json.encodeToString(presigned.headers)
                    dao.assignPresigned(
                        id = item.id,
                        batchId = createdBatch.batchId,
                        uploadId = presigned.uploadId,
                        objectKey = presigned.objectKey,
                        presignedUrl = targetUrl,
                        presignedHeadersJson = headersJson,
                        expiresAt = presigned.expiresAt,
                        state = UploadState.UPLOADING,
                        updatedAt = System.currentTimeMillis(),
                    )
                    itemById[item.id] = item.copy(
                        batchId = createdBatch.batchId,
                        uploadId = presigned.uploadId,
                        objectKey = presigned.objectKey,
                        presignedUrl = targetUrl,
                        presignedHeadersJson = headersJson,
                        expiresAt = presigned.expiresAt,
                        state = UploadState.UPLOADING,
                    )
                    presignedByItemId[item.id] = presigned
                    isLocalByItemId[item.id] = isLocalItem
                }

                val semaphore = Semaphore(batchConcurrency)
                val uploadedIds = mutableListOf<String>()
                val lock = Any()

                coroutineScope {
                    chunk.filter { it.id in itemById }.map { origItem ->
                        async(Dispatchers.IO) {
                            val item = itemById[origItem.id] ?: return@async
                            val initialPresigned = presignedByItemId[origItem.id] ?: return@async
                            val isLocalItem = isLocalByItemId[origItem.id] == true
                            semaphore.withPermit {
                                val latest = dao.getById(item.id)
                                if (isStopped || latest?.state == UploadState.CANCELLED) {
                                    return@withPermit
                                }

                                if (isLocalItem) {
                                    val staged = uploadSingleToLocalStaging(
                                        item = item,
                                        presigned = initialPresigned,
                                        container = container,
                                        onProgress = { uploaded ->
                                            dao.updateProgress(item.id, uploaded, System.currentTimeMillis())
                                        },
                                    )
                                    val completedSoFar = doneCount.incrementAndGet()
                                    if (staged) {
                                        dao.markVerificationResult(
                                            id = item.id,
                                            state = UploadState.COMPLETED,
                                            error = null,
                                            gallerySyncError = null,
                                            updatedAt = System.currentTimeMillis(),
                                        )
                                        setForegroundSafely(
                                            createForegroundInfo(
                                                completedSoFar,
                                                totalCount,
                                                "Staged $completedSoFar/$totalCount photos",
                                            ),
                                        )
                                    } else {
                                        setForegroundSafely(
                                            createForegroundInfo(
                                                completedSoFar,
                                                totalCount,
                                                "Processed $completedSoFar/$totalCount photos",
                                            ),
                                        )
                                    }
                                    return@withPermit
                                }

                                val success = uploadSingleWithRefresh(
                                    batchId = createdBatch.batchId,
                                    item = item,
                                    initialPresigned = initialPresigned,
                                    container = container,
                                    onProgress = { uploaded ->
                                        dao.updateProgress(item.id, uploaded, System.currentTimeMillis())
                                    },
                                )

                                val completedSoFar = doneCount.incrementAndGet()
                                if (success) {
                                    dao.updateStateAndProgress(
                                        item.id,
                                        UploadState.VERIFYING,
                                        item.size,
                                        null,
                                        System.currentTimeMillis(),
                                    )
                                    synchronized(lock) {
                                        uploadedIds.add(initialPresigned.uploadId)
                                    }
                                    setForegroundSafely(
                                        createForegroundInfo(
                                            completedSoFar,
                                            totalCount,
                                            "Uploaded $completedSoFar/$totalCount • Verifying…",
                                        ),
                                    )
                                } else {
                                    setForegroundSafely(
                                        createForegroundInfo(
                                            completedSoFar,
                                            totalCount,
                                            "Processed $completedSoFar/$totalCount photos",
                                        ),
                                    )
                                }
                            }
                        }
                    }.awaitAll()
                }

                if (uploadedIds.isNotEmpty()) {
                    try {
                        val completion = api.completeUploadBatch(
                            batchId = createdBatch.batchId,
                            uploadIds = uploadedIds,
                            deferGallerySync = false,
                        )
                        val syncErr = completion.gallerySyncError?.takeIf { it.isNotBlank() }
                        val statusByUploadId = completion.items.associateBy { it.uploadId }
                        for ((itemId, presigned) in presignedByItemId) {
                            if (presigned.uploadId !in uploadedIds) continue
                            val statusItem = statusByUploadId[presigned.uploadId]
                            when (statusItem?.status) {
                                "completed" -> dao.markVerificationResult(
                                    id = itemId,
                                    state = UploadState.COMPLETED,
                                    error = null,
                                    gallerySyncError = syncErr,
                                    updatedAt = System.currentTimeMillis(),
                                )

                                null -> dao.markVerificationResult(
                                    id = itemId,
                                    state = UploadState.FAILED,
                                    error = "Server did not return verification status.",
                                    gallerySyncError = null,
                                    updatedAt = System.currentTimeMillis(),
                                )

                                else -> dao.markVerificationResult(
                                    id = itemId,
                                    state = UploadState.FAILED,
                                    error = statusItem.error?.ifBlank { null } ?: "Verification failed (${statusItem.status}).",
                                    gallerySyncError = null,
                                    updatedAt = System.currentTimeMillis(),
                                )
                            }
                        }
                    } catch (e: ApiException) {
                        if (e.isNetworkError) anyNetworkFailure = true
                        for ((itemId, presigned) in presignedByItemId) {
                            if (presigned.uploadId in uploadedIds) {
                                dao.markVerificationResult(
                                    id = itemId,
                                    state = UploadState.FAILED,
                                    error = "Uploaded to storage, but verification failed: ${e.message}",
                                    gallerySyncError = null,
                                    updatedAt = System.currentTimeMillis(),
                                )
                            }
                        }
                    }
                }
            }

            container.storageRepository.refresh(forceRefresh = true)
            return if (anyNetworkFailure && runAttemptCount < 2) Result.retry() else Result.success()
        } catch (_: CancellationException) {
            dao.cancelAllActive(System.currentTimeMillis())
            return Result.success()
        }
    }

    private sealed interface BatchCreateResult {
        data class Success(
            val remainingItems: List<UploadQueueEntity>,
            val response: dev.photovault.app.core.model.CreateBatchResponse,
        ) : BatchCreateResult
        data object Unauthorized : BatchCreateResult
        data object Empty : BatchCreateResult
        data class Failed(val isNetworkError: Boolean) : BatchCreateResult
    }

    private suspend fun createBatchSkippingInvalidItems(
        api: dev.photovault.app.core.network.PhotoVaultApiClient,
        dao: dev.photovault.app.core.db.UploadQueueDao,
        initialChunk: List<UploadQueueEntity>,
        useLocalStaging: Boolean,
        doneCount: AtomicInteger,
    ): BatchCreateResult {
        val remaining = initialChunk.toMutableList()
        while (remaining.isNotEmpty()) {
            val createReq = remaining.map { item ->
                CreateFileRequest(
                    filename = item.filename,
                    contentType = item.mimeType,
                    size = item.size,
                    folder = item.folder.ifBlank { null },
                )
            }
            try {
                return BatchCreateResult.Success(
                    remainingItems = remaining.toList(),
                    response = api.createUploadBatch(
                        files = createReq,
                        uploadMode = if (useLocalStaging) "local" else null,
                    ),
                )
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    remaining.forEach {
                        dao.updateStateAndProgress(
                            it.id,
                            UploadState.FAILED,
                            0L,
                            "Session expired. Please sign in again.",
                            System.currentTimeMillis(),
                        )
                    }
                    return BatchCreateResult.Unauthorized
                }
                if (e.status == 400) {
                    val parsed = parseBatchFileError(e.message)
                    if (parsed != null && parsed.first in remaining.indices) {
                        val badItem = remaining.removeAt(parsed.first)
                        dao.updateStateAndProgress(
                            badItem.id,
                            UploadState.FAILED,
                            0L,
                            parsed.second,
                            System.currentTimeMillis(),
                        )
                        doneCount.incrementAndGet()
                        continue
                    }
                }
                remaining.forEach {
                    dao.updateStateAndProgress(
                        it.id,
                        UploadState.FAILED,
                        0L,
                        e.message,
                        System.currentTimeMillis(),
                    )
                }
                return BatchCreateResult.Failed(isNetworkError = e.isNetworkError)
            }
        }
        return BatchCreateResult.Empty
    }

    private suspend fun uploadSingleWithRefresh(
        batchId: String,
        item: UploadQueueEntity,
        initialPresigned: PresignedFile,
        container: dev.photovault.app.AppContainer,
        onProgress: suspend (Long) -> Unit,
    ): Boolean {
        val dao = container.database.uploadQueueDao()
        var current = initialPresigned
        var refreshed = false

        while (true) {
            if (UploadPolicy.isPresignedExpired(current.expiresAt) && !refreshed) {
                current = refreshPresigned(batchId, current.uploadId, container) ?: run {
                    dao.updateStateAndProgress(
                        item.id,
                        UploadState.FAILED,
                        0L,
                        "Presigned URL expired and could not be refreshed.",
                        System.currentTimeMillis(),
                    )
                    return false
                }
                refreshed = true
            }

            try {
                executePut(item, current, container, onProgress)
                return true
            } catch (e: ExpiredUploadException) {
                if (!refreshed) {
                    val next = refreshPresigned(batchId, current.uploadId, container)
                    if (next != null) {
                        current = next
                        refreshed = true
                        continue
                    }
                }
                dao.updateStateAndProgress(item.id, UploadState.FAILED, 0L, e.message, System.currentTimeMillis())
                return false
            } catch (e: IOException) {
                val latest = dao.getById(item.id)
                if (isStopped || latest?.state == UploadState.CANCELLED) {
                    dao.cancelItem(item.id, System.currentTimeMillis())
                    return false
                }
                dao.updateStateAndProgress(
                    item.id,
                    UploadState.FAILED,
                    0L,
                    e.message ?: "Network error uploading to storage.",
                    System.currentTimeMillis(),
                )
                return false
            } catch (e: Exception) {
                dao.updateStateAndProgress(
                    item.id,
                    UploadState.FAILED,
                    0L,
                    e.message ?: "Unexpected upload error.",
                    System.currentTimeMillis(),
                )
                return false
            }
        }
    }

    private suspend fun refreshPresigned(
        batchId: String,
        uploadId: String,
        container: dev.photovault.app.AppContainer,
    ): PresignedFile? {
        return try {
            val resp = container.apiClient.refreshUploadBatch(batchId, listOf(uploadId))
            resp.files.firstOrNull { it.uploadId == uploadId } ?: resp.files.firstOrNull()
        } catch (_: Exception) {
            null
        }
    }

    private suspend fun uploadSingleToLocalStaging(
        item: UploadQueueEntity,
        presigned: PresignedFile,
        container: dev.photovault.app.AppContainer,
        onProgress: suspend (Long) -> Unit,
    ): Boolean {
        val dao = container.database.uploadQueueDao()
        val localPath = presigned.localUploadUrl
        if (localPath.isNullOrBlank()) {
            dao.updateStateAndProgress(
                item.id,
                UploadState.FAILED,
                0L,
                "Local staging upload URL missing from server response.",
                System.currentTimeMillis(),
            )
            return false
        }

        return try {
            for (attempt in 0..MAX_LOCAL_STAGING_429_RETRIES) {
                val latest = dao.getById(item.id)
                if (isStopped || latest?.state == UploadState.CANCELLED) {
                    dao.cancelItem(item.id, System.currentTimeMillis())
                    return false
                }
                val body = createStreamBody(item, dao, onProgress)
                val request = container.apiClient.buildLocalStagingPutRequest(
                    localUploadPath = localPath,
                    body = body,
                    contentType = item.mimeType,
                )
                val retryWaitMs = container.apiClient.localStagingHttpClient.newCall(request).execute().use { response ->
                    if (response.isSuccessful) {
                        return true
                    }
                    if (response.code == 429 && attempt < MAX_LOCAL_STAGING_429_RETRIES) {
                        val headerSec = response.header("Retry-After")?.trim()?.toLongOrNull()
                        val baseWaitMs = if (headerSec != null && headerSec > 0L) {
                            (headerSec * 1000L).coerceIn(250L, 10_000L)
                        } else {
                            2_000L
                        }
                        return@use (baseWaitMs + attempt * 500L).coerceAtMost(10_000L)
                    }
                    val rawBody = response.body?.string().orEmpty()
                    val (_, message) = container.apiClient.parseErrorEnvelope(rawBody, response.code)
                    if (response.code == 401) {
                        container.apiClient.notifyUnauthorized()
                    }
                    dao.updateStateAndProgress(
                        item.id,
                        UploadState.FAILED,
                        0L,
                        if (response.code == 401) "Session expired. Please sign in again." else message,
                        System.currentTimeMillis(),
                    )
                    return false
                }
                dao.updateProgress(item.id, 0L, System.currentTimeMillis())
                delay(retryWaitMs)
            }
            false
        } catch (e: IOException) {
            val latest = dao.getById(item.id)
            if (isStopped || latest?.state == UploadState.CANCELLED) {
                dao.cancelItem(item.id, System.currentTimeMillis())
                return false
            }
            dao.updateStateAndProgress(
                item.id,
                UploadState.FAILED,
                0L,
                e.message ?: "Network error uploading to local staging server.",
                System.currentTimeMillis(),
            )
            false
        } catch (e: Exception) {
            dao.updateStateAndProgress(
                item.id,
                UploadState.FAILED,
                0L,
                e.message ?: "Unexpected local staging upload error.",
                System.currentTimeMillis(),
            )
            false
        }
    }

    private fun createStreamBody(
        item: UploadQueueEntity,
        dao: dev.photovault.app.core.db.UploadQueueDao,
        onProgress: suspend (Long) -> Unit,
    ): OriginalStreamBody {
        val uri = Uri.parse(item.contentUri)
        var lastCancelCheckMs = 0L
        var cachedCancelled = false
        return OriginalStreamBody(
            context = applicationContext,
            uri = uri,
            mimeType = item.mimeType,
            totalBytes = item.size,
            onProgress = { bytes ->
                kotlinx.coroutines.runBlocking { onProgress(bytes) }
            },
            isCancelled = {
                if (isStopped) return@OriginalStreamBody true
                val now = System.currentTimeMillis()
                if (now - lastCancelCheckMs >= 250L) {
                    lastCancelCheckMs = now
                    cachedCancelled = kotlinx.coroutines.runBlocking {
                        dao.getById(item.id)?.state == UploadState.CANCELLED
                    }
                }
                cachedCancelled
            },
        )
    }

    private fun executePut(
        item: UploadQueueEntity,
        presigned: PresignedFile,
        container: dev.photovault.app.AppContainer,
        onProgress: suspend (Long) -> Unit,
    ) {
        val dao = container.database.uploadQueueDao()
        val body = createStreamBody(item, dao, onProgress)

        val requestBuilder = Request.Builder()
            .url(presigned.uploadUrl)
            .method(presigned.method.ifBlank { "PUT" }, body)

        // Apply only backend-signed headers; never send Authorization or X-CSRF-Token to R2.
        for ((key, value) in presigned.headers) {
            if (key.equals("Host", ignoreCase = true) ||
                key.equals("Content-Length", ignoreCase = true) ||
                key.equals("Authorization", ignoreCase = true) ||
                key.equals("X-CSRF-Token", ignoreCase = true)
            ) {
                continue
            }
            requestBuilder.header(key, value)
        }

        container.apiClient.r2HttpClient.newCall(requestBuilder.build()).execute().use { response ->
            if (response.isSuccessful) {
                return
            }
            val bodyText = response.body?.string().orEmpty().lowercase()
            val expired = response.code == 403 &&
                (bodyText.contains("expired") || bodyText.contains("request has expired"))
            if (expired) {
                throw ExpiredUploadException("Presigned upload URL expired.")
            }
            throw IOException("Storage rejected upload (HTTP ${response.code}).")
        }
    }

    private suspend fun setForegroundSafely(info: ForegroundInfo) {
        try {
            setForeground(info)
        } catch (_: Exception) {
            // Best-effort foreground promotion on strict OEMs / background restrictions.
        }
    }

    private fun createForegroundInfo(done: Int, total: Int, contentText: String): ForegroundInfo {
        val notification = buildNotification(done, total, contentText)
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ForegroundInfo(
                NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC,
            )
        } else {
            ForegroundInfo(NOTIFICATION_ID, notification)
        }
    }

    private fun buildNotification(done: Int, total: Int, contentText: String): Notification {
        val cancelIntent = WorkManager.getInstance(applicationContext).createCancelPendingIntent(id)
        val openIntent = PendingIntent.getActivity(
            applicationContext,
            0,
            Intent(applicationContext, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        return NotificationCompat.Builder(applicationContext, NOTIFICATION_CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_upload)
            .setContentTitle("Photo Vault Upload")
            .setContentText(contentText)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setProgress(total.coerceAtLeast(1), done.coerceAtMost(total), total == 0)
            .setContentIntent(openIntent)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Cancel", cancelIntent)
            .build()
    }

    private class ExpiredUploadException(message: String) : IOException(message)

    companion object {
        const val NOTIFICATION_CHANNEL_ID = "photo_vault_uploads"
        const val NOTIFICATION_ID = 4102
        const val DEFAULT_LOCAL_STAGING_CONCURRENCY = 2
        const val MAX_LOCAL_STAGING_429_RETRIES = 6

        private val BATCH_FILE_ERROR_REGEX = Regex("""^file\[(\d+)]:\s*(.+)$""")

        /**
         * Parses backend per-file validation errors formatted as `file[<i>]: <reason>`.
         * Returns the offending item index and cleaned reason, or null if not a per-file error.
         */
        internal fun parseBatchFileError(message: String?): Pair<Int, String>? {
            if (message.isNullOrBlank()) return null
            val match = BATCH_FILE_ERROR_REGEX.matchEntire(message.trim()) ?: return null
            val index = match.groupValues[1].toIntOrNull() ?: return null
            val detail = match.groupValues[2].trim().ifEmpty { message.trim() }
            return index to detail
        }

        fun ensureNotificationChannel(context: Context) {
            val manager = context.getSystemService(NotificationManager::class.java) ?: return
            val channel = NotificationChannel(
                NOTIFICATION_CHANNEL_ID,
                context.getString(R.string.upload_notification_channel_name),
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                description = context.getString(R.string.upload_notification_channel_description)
                setShowBadge(false)
            }
            manager.createNotificationChannel(channel)
        }
    }
}
