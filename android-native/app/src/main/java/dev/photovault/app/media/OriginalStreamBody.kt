package dev.photovault.app.media

import android.content.ContentResolver
import android.content.Context
import android.net.Uri
import android.os.Build
import android.provider.MediaStore
import okhttp3.MediaType
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.RequestBody
import okio.BufferedSink
import java.io.IOException
import java.io.InputStream

/**
 * Streams untouched original image bytes directly from a MediaStore content:// URI to
 * Cloudflare R2 without copying to a temp file, decoding, compressing, or stripping EXIF/GPS.
 */
class OriginalStreamBody(
    private val context: Context,
    private val uri: Uri,
    private val mimeType: String,
    private val totalBytes: Long,
    private val onProgress: (bytesUploaded: Long) -> Unit,
    private val isCancelled: () -> Boolean = { false },
) : RequestBody() {

    override fun contentType(): MediaType? = mimeType.toMediaTypeOrNull()

    override fun contentLength(): Long = if (totalBytes > 0L) totalBytes else -1L

    override fun isOneShot(): Boolean = true

    override fun writeTo(sink: BufferedSink) {
        val stream = openOriginalInputStream(context, uri)
            ?: throw IOException("Unable to open original photo stream.")

        stream.use { input ->
            val buffer = ByteArray(BUFFER_SIZE)
            var uploaded = 0L
            var lastEmitMs = 0L
            while (true) {
                if (isCancelled()) {
                    throw IOException("Upload cancelled by user.")
                }
                val read = input.read(buffer)
                if (read == -1) break
                sink.write(buffer, 0, read)
                uploaded += read
                val now = System.currentTimeMillis()
                if (now - lastEmitMs >= PROGRESS_INTERVAL_MS || uploaded >= totalBytes) {
                    lastEmitMs = now
                    onProgress(uploaded)
                }
            }
            if (uploaded != totalBytes && totalBytes > 0L) {
                onProgress(uploaded)
            }
            sink.flush()
        }
    }

    companion object {
        private const val BUFFER_SIZE = 32 * 1024
        private const val PROGRESS_INTERVAL_MS = 150L

        /**
         * Uses MediaStore.setRequireOriginal(uri) on API 29+ when ACCESS_MEDIA_LOCATION is granted
         * so GPS and original EXIF metadata are preserved verbatim.
         */
        fun openOriginalInputStream(context: Context, uri: Uri): InputStream? {
            val resolver: ContentResolver = context.contentResolver
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q &&
                MediaPermissions.hasMediaLocationAccess(context) &&
                uri.scheme == ContentResolver.SCHEME_CONTENT
            ) {
                try {
                    val originalUri = MediaStore.setRequireOriginal(uri)
                    return resolver.openInputStream(originalUri)
                } catch (_: SecurityException) {
                    // Fallback to standard URI if system revokes original access for a specific URI.
                } catch (_: IllegalArgumentException) {
                    // Non-MediaStore document URI (e.g., SAF picker); fall back to plain URI.
                }
            }
            return resolver.openInputStream(uri)
        }
    }
}
