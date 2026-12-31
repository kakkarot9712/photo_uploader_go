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
)

@Serializable
data class PresignedFile(
    val uploadId: String,
    val objectKey: String,
    val uploadMode: String? = null,
    val uploadUrl: String = "",
    val localUploadUrl: String? = null,
    val method: String = "PUT",
    val headers: Map<String, String> = emptyMap(),
    val expiresAt: String = "",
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
data class GalleryScanResponse(
    val queued: Boolean = false,
    val status: GalleryStatusSnapshot = GalleryStatusSnapshot(),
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
