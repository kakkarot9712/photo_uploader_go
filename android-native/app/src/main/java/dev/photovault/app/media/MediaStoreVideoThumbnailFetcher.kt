package dev.photovault.app.media

import android.content.ContentUris
import android.content.Context
import android.graphics.Bitmap
import android.os.Build
import android.provider.MediaStore
import android.util.Size
import coil3.ImageLoader
import coil3.Uri
import coil3.asImage
import coil3.decode.DataSource
import coil3.fetch.FetchResult
import coil3.fetch.Fetcher
import coil3.fetch.ImageFetchResult
import coil3.request.Options
import coil3.size.Dimension
import android.net.Uri as AndroidUri

/**
 * Lightweight zero-dependency Coil 3 fetcher for local MediaStore video thumbnails
 * using Android's built-in ContentResolver.loadThumbnail (API 29+) and
 * MediaStore.Video.Thumbnails fallback (API 26-28).
 */
class MediaStoreVideoThumbnailFetcher(
    private val context: Context,
    private val uri: AndroidUri,
    private val options: Options,
) : Fetcher {
    override suspend fun fetch(): FetchResult? {
        val bitmap = loadVideoThumbnail(context, uri, options) ?: return null
        return ImageFetchResult(
            image = bitmap.asImage(),
            isSampled = true,
            dataSource = DataSource.DISK,
        )
    }

    private fun loadVideoThumbnail(
        context: Context,
        uri: AndroidUri,
        options: Options,
    ): Bitmap? {
        return try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val width = (options.size.width as? Dimension.Pixels)?.px?.coerceIn(64, 1440) ?: 512
                val height = (options.size.height as? Dimension.Pixels)?.px?.coerceIn(64, 1440) ?: 512
                context.contentResolver.loadThumbnail(uri, Size(width, height), null)
            } else {
                val id = ContentUris.parseId(uri)
                @Suppress("DEPRECATION")
                MediaStore.Video.Thumbnails.getThumbnail(
                    context.contentResolver,
                    id,
                    MediaStore.Video.Thumbnails.MINI_KIND,
                    null,
                )
            }
        } catch (_: Exception) {
            null
        }
    }

    class Factory(private val context: Context) : Fetcher.Factory<Uri> {
        override fun create(
            data: Uri,
            options: Options,
            imageLoader: ImageLoader,
        ): Fetcher? {
            if (data.scheme != "content") return null
            val androidUri = AndroidUri.parse(data.toString())
            val isVideoUri = androidUri.authority == MediaStore.AUTHORITY &&
                androidUri.path?.contains("/video/") == true
            val isVideoMime = if (!isVideoUri) {
                try {
                    context.contentResolver.getType(androidUri)?.startsWith("video/") == true
                } catch (_: Exception) {
                    false
                }
            } else {
                false
            }
            if (!isVideoUri && !isVideoMime) return null
            return MediaStoreVideoThumbnailFetcher(context.applicationContext, androidUri, options)
        }
    }
}
