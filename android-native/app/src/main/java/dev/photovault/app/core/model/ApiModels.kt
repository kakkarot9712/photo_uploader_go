package dev.photovault.app.core.model

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

@Serializable
data class ApiErrorEnvelope(
    val error: ApiErrorDetail? = null,
)

@Serializable
data class ApiErrorDetail(
    val code: String = "request_failed",
    val message: String = "Request failed.",
)

@Serializable
data class HealthResponse(
    val status: String = "",
    val reason: String? = null,
)

@Serializable
data class LoginRequest(
    val username: String,
    val password: String,
)

@Serializable
data class SessionResponse(
    val authenticated: Boolean = false,
    val username: String = "",
    val csrfToken: String = "",
    val expiresAt: String = "",
    val sessionToken: String? = null,
)

@Serializable
data class OkResponse(
    val ok: Boolean = false,
)

@Serializable
data class AppMetaResponse(
    val version: String = "dev",
    val immichPublicUrl: String? = null,
    val maxUploadSizeBytes: Long = UploadPolicy.DEFAULT_MAX_FILE_BYTES,
    val maxBatchSize: Int = UploadPolicy.DEFAULT_MAX_BATCH_SIZE,
    val maxStorageBytes: Long = 0L,
    val allowedMimeTypes: List<String> = UploadPolicy.DEFAULT_ALLOWED_MIMES,
    val presignedUrlTtlSeconds: Long = 900L,
    val localStagingEnabled: Boolean = false,
    val localStagingMaxConcurrent: Int? = null,
)

@Serializable
data class CreateFileRequest(
    val filename: String,
    val contentType: String,
    val size: Long,
    val folder: String? = null,
)

@Serializable
data class CreateBatchRequest(
    val files: List<CreateFileRequest>,
    val uploadMode: String? = null,
)

@Serializable
data class UploadIdsRequest(
    val uploadIds: List<String>? = null,
    val deferGallerySync: Boolean? = null,
)

@Serializable
data class PresignedFile(
    val uploadId: String = "",
    val objectKey: String,
    val uploadMode: String? = null,
    val uploadUrl: String = "",
    val localUploadUrl: String? = null,
    val method: String = "PUT",
    val headers: Map<String, String> = emptyMap(),
    val expiresAt: String = "",
    val skipped: Boolean = false,
    val skipReason: String? = null,
)

@Serializable
data class CreateBatchResponse(
    val batchId: String,
    val uploadMode: String? = null,
    val files: List<PresignedFile>,
)

@Serializable
data class RefreshBatchResponse(
    val batchId: String,
    val files: List<PresignedFile>,
)

@Serializable
data class ItemStatusView(
    val uploadId: String,
    val objectKey: String,
    val photoId: String? = null,
    val originalFilename: String,
    val contentType: String,
    val declaredSize: Long,
    val actualSize: Long? = null,
    val status: String,
    val error: String? = null,
    val expiresAt: String = "",
    val updatedAt: String = "",
)

@Serializable
data class BatchStatusView(
    val batchId: String,
    val status: String,
    val createdAt: String = "",
    val updatedAt: String = "",
    val completedAt: String? = null,
    val items: List<ItemStatusView> = emptyList(),
)

@Serializable
data class CompleteBatchResponse(
    val batchId: String,
    val status: String,
    val completedCount: Int = 0,
    val failedCount: Int = 0,
    val pendingCount: Int = 0,
    val gallerySyncScheduled: Boolean = false,
    val gallerySyncError: String? = null,
    val items: List<ItemStatusView> = emptyList(),
)

@Serializable
data class PhotoView(
    val photoId: String,
    val objectKey: String,
    val filename: String,
    val size: Long = 0L,
    val etag: String? = null,
    val contentType: String? = null,
    val lastModified: String = "",
)

@Serializable
data class ListPhotosResponse(
    val photos: List<PhotoView> = emptyList(),
    val folders: List<String> = emptyList(),
    val folder: String? = null,
    val nextContinuationToken: String? = null,
    val hasMore: Boolean = false,
)

@Serializable
data class DownloadPhotoResponse(
    val photoId: String,
    val downloadUrl: String,
    val method: String = "GET",
    val expiresAt: String = "",
)

@Serializable
data class DeletePhotoResponse(
    val ok: Boolean = false,
    val photoId: String = "",
    val gallerySyncScheduled: Boolean = false,
    val gallerySyncError: String? = null,
)

@Serializable
data class DeleteFolderResponse(
    val ok: Boolean = false,
    val folder: String = "",
    val deletedCount: Int = 0,
    val failedCount: Int = 0,
    val hasMore: Boolean = false,
    val gallerySyncScheduled: Boolean = false,
    val gallerySyncError: String? = null,
)

@Serializable
data class UsageReport(
    val totalBytes: Long = 0L,
    val objectCount: Long = 0L,
    val quotaBytes: Long = 0L,
    val remainingBytes: Long = 0L,
    val reservedBytes: Long = 0L,
    val pendingUploadCount: Long = 0L,
    val cachedAt: String = "",
)

@Serializable
data class StagingStatsPayload(
    val usedBytes: Long = 0L,
    val maxBytes: Long = 0L,
    val freeBytes: Long = 0L,
    val minFreeBytes: Long = 0L,
    val pendingFiles: Long = 0L,
    val processingFiles: Long = 0L,
    val cleanupPendingFiles: Long = 0L,
    val retainedFiles: Long = 0L,
    val failedFiles: Long = 0L,
    val tempFiles: Long = 0L,
    val healthy: Boolean = false,
    val unhealthyReason: String? = null,
)

@Serializable
data class SystemMemoryStats(
    val totalBytes: Long = 0L,
    val usedBytes: Long = 0L,
    val availableBytes: Long = 0L,
    val cachedBytes: Long = 0L,
    val swapTotalBytes: Long = 0L,
    val swapUsedBytes: Long = 0L,
)

@Serializable
data class ProcessMemoryStats(
    val found: Boolean = false,
    val pid: Int? = null,
    val processCount: Int? = null,
    val rssBytes: Long = 0L,
    val swapBytes: Long = 0L,
    val threads: Int = 0,
    val deltaBytes: Long = 0L,
)

@Serializable
data class SelfMemoryStats(
    val pid: Int = 0,
    val rssBytes: Long = 0L,
    val swapBytes: Long = 0L,
    val goHeapAllocBytes: Long = 0L,
    val goHeapInuseBytes: Long = 0L,
    val goSysBytes: Long = 0L,
    val goroutines: Int = 0,
    val deltaBytes: Long = 0L,
)

@Serializable
data class MemorySample(
    val ts: Long = 0L,
    val mergerfsRssBytes: Long = 0L,
    val rcloneRssBytes: Long = 0L,
    val photoVaultRssBytes: Long = 0L,
    val systemUsedBytes: Long = 0L,
)

@Serializable
data class MemorySnapshot(
    val supported: Boolean = false,
    val sampledAt: String = "",
    val system: SystemMemoryStats = SystemMemoryStats(),
    val photoVault: SelfMemoryStats = SelfMemoryStats(),
    val mergerfs: ProcessMemoryStats = ProcessMemoryStats(),
    val rclone: ProcessMemoryStats = ProcessMemoryStats(),
    val history: List<MemorySample> = emptyList(),
    val windowSeconds: Long = 0L,
    val leakWarning: String? = null,
    val unavailableMsg: String? = null,
)

@Serializable
data class StagingStatusResponse(
    val enabled: Boolean = false,
    val staging: StagingStatsPayload = StagingStatsPayload(),
    val memory: MemorySnapshot? = null,
)

@Serializable
data class FlushMemoryRequest(
    val clearRcloneCache: Boolean = false,
)

@Serializable
data class MemoryFlushResponse(
    val ok: Boolean = false,
    val freedGoHeapBytes: Long = 0L,
    val rcloneCacheCleared: Boolean = false,
    val rcloneError: String? = null,
    val memory: MemorySnapshot? = null,
)

@Serializable
data class StagingFlushResponse(
    val ok: Boolean = false,
    val removedFiles: Int = 0,
    val freedBytes: Long = 0L,
    val tempFilesRemoved: Int = 0,
    val skippedUnverifiedCount: Int = 0,
    val failedCount: Int = 0,
    val status: StagingStatusResponse? = null,
)

@Serializable
data class StagingVerifyResponse(
    val ok: Boolean = false,
    val checkedDbItems: Int = 0,
    val verifiedInR2: Int = 0,
    val requeuedForR2: Int = 0,
    val orphansInR2: Int = 0,
    val orphansOnDisk: Int = 0,
    val missingLocal: Int = 0,
    val failedChecks: Int = 0,
    val status: StagingStatusResponse? = null,
)

@Serializable
data class GalleryStatusSnapshot(
    val pending: Boolean = false,
    val syncInProgress: Boolean = false,
    val pendingReason: String? = null,
    val lastScanRequestedAt: String? = null,
    val lastScanCompletedAt: String? = null,
    val lastError: String? = null,
    val consecutiveFailures: Int = 0,
    val nextAttemptAt: String? = null,
)

@Serializable
data class QueueCounts(
    val active: Int = 0,
    val waiting: Int = 0,
    val delayed: Int = 0,
) {
    val total: Int get() = active + waiting
}

@Serializable
data class ImmichQueuesSnapshot(
    val supported: Boolean = false,
    val library: QueueCounts = QueueCounts(),
    val thumbnailGeneration: QueueCounts = QueueCounts(),
    val checkedAt: String = "",
)

@Serializable
data class GalleryScanResponse(
    val queued: Boolean = false,
    val status: GalleryStatusSnapshot = GalleryStatusSnapshot(),
)

@Serializable
data class CacheWarmStatus(
    val state: String = "idle",
    val lastWarmedAt: String? = null,
    val durationMs: Long = 0L,
    val attempts: Int = 0,
    val lastError: String? = null,
)

@Serializable
data class WarmCacheResponse(
    val started: Boolean = false,
    val status: CacheWarmStatus = CacheWarmStatus(),
)

@Serializable
data class DashboardSnapshot(
    val type: String = "snapshot",
    val usage: UsageReport? = null,
    val gallery: GalleryStatusSnapshot? = null,
    val staging: StagingStatusResponse? = null,
    val cacheWarm: CacheWarmStatus? = null,
    val serverTime: String = "",
)

@Serializable
enum class ThemeMode {
    @SerialName("system")
    SYSTEM,

    @SerialName("light")
    LIGHT,

    @SerialName("dark")
    DARK,
}
