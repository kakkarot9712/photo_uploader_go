package dev.photovault.app.media

import android.content.ContentResolver
import android.content.ContentUris
import android.content.Context
import android.database.Cursor
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.MediaStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

data class DeviceAlbum(
    val id: String,
    val name: String,
    val count: Int,
)

data class DevicePhoto(
    val id: Long,
    val uri: Uri,
    val filename: String,
    val mimeType: String,
    val size: Long,
    val dateAddedSec: Long,
    val dateModifiedSec: Long,
    val bucketId: String,
    val bucketName: String,
    val width: Int,
    val height: Int,
    val isVideo: Boolean = false,
    val durationMs: Long = 0L,
)

data class DevicePhotoPage(
    val photos: List<DevicePhoto>,
    val hasMore: Boolean,
    val nextOffset: Int,
)

class DeviceMediaRepository(
    private val context: Context,
) {
    suspend fun loadAlbums(): List<DeviceAlbum> = withContext(Dispatchers.IO) {
        val includeImages = MediaPermissions.hasImageAccess(context)
        val includeVideos = MediaPermissions.hasVideoAccess(context)
        val mediaFilter = mediaTypeSelection(includeImages, includeVideos)
            ?: return@withContext emptyList()

        val resolver = context.contentResolver
        val collection = filesCollectionUri()
        val projection = arrayOf(
            MediaStore.Files.FileColumns.BUCKET_ID,
            MediaStore.Files.FileColumns.BUCKET_DISPLAY_NAME,
        )
        val counts = LinkedHashMap<String, Pair<String, Int>>()
        var total = 0

        val sortOrder = "${MediaStore.Files.FileColumns.DATE_MODIFIED} DESC"
        resolver.query(collection, projection, mediaFilter, null, sortOrder)?.use { cursor ->
            val bucketIdIdx = cursor.getColumnIndex(MediaStore.Files.FileColumns.BUCKET_ID)
            val bucketNameIdx = cursor.getColumnIndex(MediaStore.Files.FileColumns.BUCKET_DISPLAY_NAME)
            while (cursor.moveToNext()) {
                val id = if (bucketIdIdx >= 0) cursor.getString(bucketIdIdx).orEmpty() else ""
                val name = if (bucketNameIdx >= 0) cursor.getString(bucketNameIdx).orEmpty().ifBlank { "Other" } else "Other"
                if (id.isNotEmpty()) {
                    val prev = counts[id]
                    counts[id] = (prev?.first ?: name) to ((prev?.second ?: 0) + 1)
                }
                total++
            }
        }

        val allLabel = when {
            includeImages && includeVideos -> "All Media"
            includeVideos -> "All Videos"
            else -> "All Photos"
        }
        val albums = ArrayList<DeviceAlbum>(counts.size + 1)
        albums.add(DeviceAlbum(id = ALL_ALBUMS_ID, name = allLabel, count = total))
        counts.entries
            .sortedByDescending { it.value.second }
            .forEach { (id, pair) ->
                albums.add(DeviceAlbum(id = id, name = pair.first, count = pair.second))
            }
        albums
    }

    suspend fun loadPhotosPage(
        albumId: String = ALL_ALBUMS_ID,
        offset: Int = 0,
        limit: Int = PAGE_SIZE,
    ): DevicePhotoPage = withContext(Dispatchers.IO) {
        val includeImages = MediaPermissions.hasImageAccess(context)
        val includeVideos = MediaPermissions.hasVideoAccess(context)
        val mediaFilter = mediaTypeSelection(includeImages, includeVideos)
            ?: return@withContext DevicePhotoPage(emptyList(), hasMore = false, nextOffset = offset)

        val resolver = context.contentResolver
        val collection = filesCollectionUri()
        val projection = mediaProjection()

        val selection = if (albumId != ALL_ALBUMS_ID) {
            "$mediaFilter AND ${MediaStore.Files.FileColumns.BUCKET_ID} = ?"
        } else {
            mediaFilter
        }
        val selectionArgs = if (albumId != ALL_ALBUMS_ID) arrayOf(albumId) else null

        val fetchLimit = limit + 1
        val cursor = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val args = Bundle().apply {
                putInt(ContentResolver.QUERY_ARG_LIMIT, fetchLimit)
                putInt(ContentResolver.QUERY_ARG_OFFSET, offset)
                putStringArray(
                    ContentResolver.QUERY_ARG_SORT_COLUMNS,
                    arrayOf(MediaStore.Files.FileColumns.DATE_MODIFIED, MediaStore.Files.FileColumns._ID),
                )
                putInt(ContentResolver.QUERY_ARG_SORT_DIRECTION, ContentResolver.QUERY_SORT_DIRECTION_DESCENDING)
                putString(ContentResolver.QUERY_ARG_SQL_SELECTION, selection)
                if (selectionArgs != null) {
                    putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, selectionArgs)
                }
            }
            resolver.query(collection, projection, args, null)
        } else {
            val sortOrder = "${MediaStore.Files.FileColumns.DATE_MODIFIED} DESC, ${MediaStore.Files.FileColumns._ID} DESC"
            resolver.query(collection, projection, selection, selectionArgs, sortOrder)
        }

        val items = ArrayList<DevicePhoto>(limit)
        var hasMore = false
        val imageUri = imageCollectionUri()
        val videoUri = videoCollectionUri()

        cursor?.use { c ->
            val cols = ColumnIndices.from(c)
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R && offset > 0) {
                if (!c.moveToPosition(offset - 1)) {
                    return@withContext DevicePhotoPage(emptyList(), hasMore = false, nextOffset = offset)
                }
            }

            while (c.moveToNext()) {
                if (items.size >= limit) {
                    hasMore = true
                    break
                }
                items.add(readMediaRow(c, cols, imageUri, videoUri))
            }
        }

        DevicePhotoPage(
            photos = items,
            hasMore = hasMore,
            nextOffset = offset + items.size,
        )
    }

    suspend fun loadAllPhotosInAlbum(
        albumId: String = ALL_ALBUMS_ID,
    ): List<DevicePhoto> = withContext(Dispatchers.IO) {
        val includeImages = MediaPermissions.hasImageAccess(context)
        val includeVideos = MediaPermissions.hasVideoAccess(context)
        val mediaFilter = mediaTypeSelection(includeImages, includeVideos)
            ?: return@withContext emptyList()

        val resolver = context.contentResolver
        val collection = filesCollectionUri()
        val projection = mediaProjection()

        val selection = if (albumId != ALL_ALBUMS_ID) {
            "$mediaFilter AND ${MediaStore.Files.FileColumns.BUCKET_ID} = ?"
        } else {
            mediaFilter
        }
        val selectionArgs = if (albumId != ALL_ALBUMS_ID) arrayOf(albumId) else null

        val cursor = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val args = Bundle().apply {
                putStringArray(
                    ContentResolver.QUERY_ARG_SORT_COLUMNS,
                    arrayOf(MediaStore.Files.FileColumns.DATE_MODIFIED, MediaStore.Files.FileColumns._ID),
                )
                putInt(ContentResolver.QUERY_ARG_SORT_DIRECTION, ContentResolver.QUERY_SORT_DIRECTION_DESCENDING)
                putString(ContentResolver.QUERY_ARG_SQL_SELECTION, selection)
                if (selectionArgs != null) {
                    putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, selectionArgs)
                }
            }
            resolver.query(collection, projection, args, null)
        } else {
            val sortOrder = "${MediaStore.Files.FileColumns.DATE_MODIFIED} DESC, ${MediaStore.Files.FileColumns._ID} DESC"
            resolver.query(collection, projection, selection, selectionArgs, sortOrder)
        }

        val items = ArrayList<DevicePhoto>()
        val imageUri = imageCollectionUri()
        val videoUri = videoCollectionUri()
        cursor?.use { c ->
            val cols = ColumnIndices.from(c)
            while (c.moveToNext()) {
                items.add(readMediaRow(c, cols, imageUri, videoUri))
            }
        }

        items
    }

    private fun readMediaRow(
        c: Cursor,
        cols: ColumnIndices,
        imageUri: Uri,
        videoUri: Uri,
    ): DevicePhoto {
        val id = c.getLong(cols.idIdx)
        val mediaType = if (cols.mediaTypeIdx >= 0 && !c.isNull(cols.mediaTypeIdx)) {
            c.getInt(cols.mediaTypeIdx)
        } else {
            MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE
        }
        val mime = if (cols.mimeIdx >= 0) c.getString(cols.mimeIdx).orEmpty() else ""
        val isVideo = mediaType == MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO ||
            mime.startsWith("video/", ignoreCase = true)
        val size = if (cols.sizeIdx >= 0 && !c.isNull(cols.sizeIdx)) c.getLong(cols.sizeIdx) else 0L
        val fallbackName = if (isVideo) "video_$id.mp4" else "photo_$id.jpg"
        val name = if (cols.nameIdx >= 0) c.getString(cols.nameIdx).orEmpty().ifBlank { fallbackName } else fallbackName
        val added = if (cols.addedIdx >= 0 && !c.isNull(cols.addedIdx)) c.getLong(cols.addedIdx) else 0L
        val mod = if (cols.modIdx >= 0 && !c.isNull(cols.modIdx)) c.getLong(cols.modIdx) else added
        val bId = if (cols.bucketIdIdx >= 0) c.getString(cols.bucketIdIdx).orEmpty() else ""
        val bName = if (cols.bucketNameIdx >= 0) c.getString(cols.bucketNameIdx).orEmpty() else ""
        val w = if (cols.widthIdx >= 0 && !c.isNull(cols.widthIdx)) c.getInt(cols.widthIdx) else 0
        val h = if (cols.heightIdx >= 0 && !c.isNull(cols.heightIdx)) c.getInt(cols.heightIdx) else 0
        val duration = if (isVideo && cols.durationIdx >= 0 && !c.isNull(cols.durationIdx)) {
            c.getLong(cols.durationIdx).coerceAtLeast(0L)
        } else {
            0L
        }
        val uri = ContentUris.withAppendedId(if (isVideo) videoUri else imageUri, id)
        return DevicePhoto(
            id = id,
            uri = uri,
            filename = name,
            mimeType = mime,
            size = size,
            dateAddedSec = added,
            dateModifiedSec = mod,
            bucketId = bId,
            bucketName = bName,
            width = w,
            height = h,
            isVideo = isVideo,
            durationMs = duration,
        )
    }

    private fun mediaProjection(): Array<String> = arrayOf(
        MediaStore.Files.FileColumns._ID,
        MediaStore.Files.FileColumns.MEDIA_TYPE,
        MediaStore.Files.FileColumns.DISPLAY_NAME,
        MediaStore.Files.FileColumns.MIME_TYPE,
        MediaStore.Files.FileColumns.SIZE,
        MediaStore.Files.FileColumns.DATE_ADDED,
        MediaStore.Files.FileColumns.DATE_MODIFIED,
        MediaStore.Files.FileColumns.BUCKET_ID,
        MediaStore.Files.FileColumns.BUCKET_DISPLAY_NAME,
        MediaStore.Files.FileColumns.WIDTH,
        MediaStore.Files.FileColumns.HEIGHT,
        MediaStore.Video.Media.DURATION,
    )

    private fun mediaTypeSelection(includeImages: Boolean, includeVideos: Boolean): String? = when {
        includeImages && includeVideos ->
            "${MediaStore.Files.FileColumns.MEDIA_TYPE} IN (${MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE}, ${MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO})"
        includeImages ->
            "${MediaStore.Files.FileColumns.MEDIA_TYPE} = ${MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE}"
        includeVideos ->
            "${MediaStore.Files.FileColumns.MEDIA_TYPE} = ${MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO}"
        else -> null
    }

    private fun filesCollectionUri(): Uri {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            MediaStore.Files.getContentUri(MediaStore.VOLUME_EXTERNAL)
        } else {
            MediaStore.Files.getContentUri("external")
        }
    }

    private fun imageCollectionUri(): Uri {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL)
        } else {
            MediaStore.Images.Media.EXTERNAL_CONTENT_URI
        }
    }

    private fun videoCollectionUri(): Uri {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL)
        } else {
            MediaStore.Video.Media.EXTERNAL_CONTENT_URI
        }
    }

    private data class ColumnIndices(
        val idIdx: Int,
        val mediaTypeIdx: Int,
        val nameIdx: Int,
        val mimeIdx: Int,
        val sizeIdx: Int,
        val addedIdx: Int,
        val modIdx: Int,
        val bucketIdIdx: Int,
        val bucketNameIdx: Int,
        val widthIdx: Int,
        val heightIdx: Int,
        val durationIdx: Int,
    ) {
        companion object {
            fun from(c: Cursor) = ColumnIndices(
                idIdx = c.getColumnIndexOrThrow(MediaStore.Files.FileColumns._ID),
                mediaTypeIdx = c.getColumnIndex(MediaStore.Files.FileColumns.MEDIA_TYPE),
                nameIdx = c.getColumnIndex(MediaStore.Files.FileColumns.DISPLAY_NAME),
                mimeIdx = c.getColumnIndex(MediaStore.Files.FileColumns.MIME_TYPE),
                sizeIdx = c.getColumnIndex(MediaStore.Files.FileColumns.SIZE),
                addedIdx = c.getColumnIndex(MediaStore.Files.FileColumns.DATE_ADDED),
                modIdx = c.getColumnIndex(MediaStore.Files.FileColumns.DATE_MODIFIED),
                bucketIdIdx = c.getColumnIndex(MediaStore.Files.FileColumns.BUCKET_ID),
                bucketNameIdx = c.getColumnIndex(MediaStore.Files.FileColumns.BUCKET_DISPLAY_NAME),
                widthIdx = c.getColumnIndex(MediaStore.Files.FileColumns.WIDTH),
                heightIdx = c.getColumnIndex(MediaStore.Files.FileColumns.HEIGHT),
                durationIdx = c.getColumnIndex(MediaStore.Video.Media.DURATION),
            )
        }
    }

    companion object {
        const val ALL_ALBUMS_ID = "__all__"
        const val PAGE_SIZE = 90
    }
}
