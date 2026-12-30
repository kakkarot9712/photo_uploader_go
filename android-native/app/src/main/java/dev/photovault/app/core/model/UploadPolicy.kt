package dev.photovault.app.core.model

import java.net.URI
import java.time.Duration
import java.time.Instant
import java.util.Locale
import kotlin.math.abs

object UploadPolicy {
    val DEFAULT_ALLOWED_MIMES = listOf(
        "image/jpeg",
        "image/png",
        "image/webp",
        "image/heic",
        "image/heif",
        "image/gif",
        "image/avif",
        "image/tiff",
        "video/mp4",
        "video/quicktime",
        "video/webm",
        "video/x-matroska",
        "video/3gpp",
        "video/x-msvideo",
    )

    const val DEFAULT_MAX_FILE_BYTES = 300L * 1024L * 1024L
    const val DEFAULT_MAX_BATCH_SIZE = 100

    private val EXT_TO_MIME = mapOf(
        ".jpg" to "image/jpeg",
        ".jpeg" to "image/jpeg",
        ".jpe" to "image/jpeg",
        ".png" to "image/png",
        ".webp" to "image/webp",
        ".heic" to "image/heic",
        ".heif" to "image/heif",
        ".hif" to "image/heif",
        ".gif" to "image/gif",
        ".avif" to "image/avif",
        ".tif" to "image/tiff",
        ".tiff" to "image/tiff",
        ".mp4" to "video/mp4",
        ".m4v" to "video/mp4",
        ".mov" to "video/quicktime",
        ".webm" to "video/webm",
        ".mkv" to "video/x-matroska",
        ".3gp" to "video/3gpp",
        ".3gpp" to "video/3gpp",
        ".avi" to "video/x-msvideo",
    )

    fun extensionOf(filename: String): String {
        val dot = filename.lastIndexOf('.')
        if (dot < 0) return ""
        return filename.substring(dot).lowercase(Locale.ROOT)
    }

    fun resolveMimeType(filename: String, reportedMime: String?): String {
        val cleaned = reportedMime
            ?.substringBefore(';')
            ?.trim()
            ?.lowercase(Locale.ROOT)
            .orEmpty()
        if (cleaned.isNotEmpty() && cleaned != "application/octet-stream") {
            return if (cleaned == "image/jpg") "image/jpeg" else cleaned
        }
        return EXT_TO_MIME[extensionOf(filename)] ?: cleaned
    }

    data class ValidationResult(
        val valid: Boolean,
        val contentType: String,
        val error: String? = null,
    )

    fun validatePhotoFile(
        filename: String,
        size: Long,
        reportedMime: String?,
        meta: AppMetaResponse? = null,
    ): ValidationResult {
        val allowed = meta?.allowedMimeTypes?.takeIf { it.isNotEmpty() } ?: DEFAULT_ALLOWED_MIMES
        val maxBytes = meta?.maxUploadSizeBytes?.takeIf { it > 0 } ?: DEFAULT_MAX_FILE_BYTES
        val contentType = resolveMimeType(filename, reportedMime)

        if (filename.trim().isEmpty()) {
            return ValidationResult(false, contentType, "File has an empty name.")
        }
        if (size <= 0L) {
            return ValidationResult(false, contentType, "File is empty.")
        }
        if (size > maxBytes) {
            val mb = maxBytes / (1024L * 1024L)
            return ValidationResult(false, contentType, "Exceeds maximum file size of $mb MB.")
        }
        if (contentType.isEmpty() || !allowed.contains(contentType)) {
            val msg = if (contentType.isNotEmpty()) {
                "Unsupported format ($contentType)."
            } else {
                "Unsupported or unknown image format."
            }
            return ValidationResult(false, contentType, msg)
        }
        return ValidationResult(true, contentType)
    }

    /**
     * Normalizes a relative R2 folder prefix matching Go's storage.NormalizeRelativePrefix.
     * Returns Result.success("") for root/empty, or "trips/goa/" with a trailing slash.
     */
    fun normalizeFolderPrefix(raw: String?): Result<String> {
        val p = raw?.trim().orEmpty()
        if (p.isEmpty() || p == "/") return Result.success("")
        if (p.startsWith("/") || p.contains('\\') || p.contains('\u0000')) {
            return Result.failure(IllegalArgumentException("Folder cannot start with '/' or contain backslashes."))
        }
        if (p.any { it.isISOControl() }) {
            return Result.failure(IllegalArgumentException("Folder cannot contain control characters."))
        }
        val trimmed = p.trimEnd('/')
        val segments = trimmed.split('/')
        for (seg in segments) {
            if (seg.isEmpty() || seg == "." || seg == "..") {
                return Result.failure(IllegalArgumentException("Invalid folder segment '$seg'."))
            }
        }
        return Result.success(segments.joinToString("/") + "/")
    }

    fun folderDisplayLabel(folder: String): String {
        val trimmed = folder.trim().trim('/')
        return if (trimmed.isEmpty()) "Default (YYYY/MM)" else trimmed
    }

    fun folderLeafName(folder: String): String {
        val trimmed = folder.trim().trim('/')
        if (trimmed.isEmpty()) return "Root"
        return trimmed.substringAfterLast('/')
    }

    fun parentFolder(folder: String): String {
        val trimmed = folder.trim().trim('/')
        val idx = trimmed.lastIndexOf('/')
        return if (idx < 0) "" else trimmed.substring(0, idx) + "/"
    }

    fun folderBreadcrumbs(folder: String): List<Pair<String, String>> {
        val trimmed = folder.trim().trim('/')
        if (trimmed.isEmpty()) return emptyList()
        val parts = trimmed.split('/').filter { it.isNotEmpty() }
        val result = ArrayList<Pair<String, String>>(parts.size)
        val acc = StringBuilder()
        for (part in parts) {
            acc.append(part).append('/')
            result.add(part to acc.toString())
        }
        return result
    }

    fun normalizeBaseUrl(raw: String?): String {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return ""
        val candidate = if (trimmed.contains("://")) trimmed else "http://$trimmed"
        return try {
            val uri = URI(candidate)
            val scheme = uri.scheme?.lowercase(Locale.ROOT)
            if ((scheme == "http" || scheme == "https") && !uri.host.isNullOrBlank()) {
                candidate.trimEnd('/')
            } else {
                ""
            }
        } catch (_: Exception) {
            ""
        }
    }

    fun sanitizeDisplayUrl(raw: String?): String {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return ""
        return try {
            val uri = URI(trimmed)
            val scheme = uri.scheme?.lowercase(Locale.ROOT)
            if ((scheme == "http" || scheme == "https") && !uri.host.isNullOrBlank()) {
                trimmed.trimEnd('/')
            } else {
                ""
            }
        } catch (_: Exception) {
            ""
        }
    }

    fun isPresignedExpired(expiresAtIso: String?, skewMs: Long = 15_000L, nowMs: Long = System.currentTimeMillis()): Boolean {
        if (expiresAtIso.isNullOrBlank()) return false
        return try {
            val expiresMs = Instant.parse(expiresAtIso).toEpochMilli()
            nowMs + skewMs >= expiresMs
        } catch (_: Exception) {
            false
        }
    }

    fun formatBytes(bytes: Long): String {
        if (bytes <= 0L) return "0 B"
        val units = arrayOf("B", "KB", "MB", "GB", "TB")
        var value = bytes.toDouble()
        var idx = 0
        while (value >= 1024.0 && idx < units.lastIndex) {
            value /= 1024.0
            idx++
        }
        return if (idx == 0) {
            "${bytes} B"
        } else {
            String.format(Locale.US, "%.1f %s", value, units[idx])
        }
    }

    fun formatRelativeTime(isoString: String?, now: Instant = Instant.now()): String {
        if (isoString.isNullOrBlank()) return "Never"
        return try {
            val then = Instant.parse(isoString)
            val seconds = Duration.between(then, now).seconds
            val absSec = abs(seconds)
            val suffix = if (seconds >= 0) "ago" else "from now"
            when {
                absSec < 45 -> if (seconds >= 0) "Just now" else "In a moment"
                absSec < 3600 -> "${absSec / 60}m $suffix"
                absSec < 86400 -> "${absSec / 3600}h $suffix"
                absSec < 86400 * 30 -> "${absSec / 86400}d $suffix"
                else -> then.toString().substringBefore('T')
            }
        } catch (_: Exception) {
            isoString
        }
    }
}
