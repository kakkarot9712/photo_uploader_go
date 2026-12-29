package dev.photovault.app.media

import android.content.ContentResolver
import android.content.ContentUris
import android.content.Context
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
        val resolver = context.contentResolver
        val collection = mediaCollectionUri()
        val projection = arrayOf(
            MediaStore.Images.Media.BUCKET_ID,
            MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
        )
        val counts = LinkedHashMap<String, Pair<String, Int>>()
        var total = 0

        val sortOrder = "${MediaStore.Images.Media.DATE_MODIFIED} DESC"
        resolver.query(collection, projection, null, null, sortOrder)?.use { cursor ->
            val bucketIdIdx = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_ID)
            val bucketNameIdx = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME)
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

        val albums = ArrayList<DeviceAlbum>(counts.size + 1)
        albums.add(DeviceAlbum(id = ALL_ALBUMS_ID, name = "All Photos", count = total))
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
        val resolver = context.contentResolver
        val collection = mediaCollectionUri()
        val projection = arrayOf(
            MediaStore.Images.Media._ID,
            MediaStore.Images.Media.DISPLAY_NAME,
            MediaStore.Images.Media.MIME_TYPE,
            MediaStore.Images.Media.SIZE,
            MediaStore.Images.Media.DATE_ADDED,
            MediaStore.Images.Media.DATE_MODIFIED,
            MediaStore.Images.Media.BUCKET_ID,
            MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
            MediaStore.Images.Media.WIDTH,
            MediaStore.Images.Media.HEIGHT,
        )

        val selection = if (albumId != ALL_ALBUMS_ID) {
            "${MediaStore.Images.Media.BUCKET_ID} = ?"
        } else {
            null
        }
        val selectionArgs = if (albumId != ALL_ALBUMS_ID) arrayOf(albumId) else null

        val fetchLimit = limit + 1
        val cursor = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val args = Bundle().apply {
                putInt(ContentResolver.QUERY_ARG_LIMIT, fetchLimit)
                putInt(ContentResolver.QUERY_ARG_OFFSET, offset)
                putStringArray(
                    ContentResolver.QUERY_ARG_SORT_COLUMNS,
                    arrayOf(MediaStore.Images.Media.DATE_MODIFIED, MediaStore.Images.Media._ID),
                )
                putInt(ContentResolver.QUERY_ARG_SORT_DIRECTION, ContentResolver.QUERY_SORT_DIRECTION_DESCENDING)
                if (selection != null && selectionArgs != null) {
                    putString(ContentResolver.QUERY_ARG_SQL_SELECTION, selection)
                    putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, selectionArgs)
                }
            }
            resolver.query(collection, projection, args, null)
        } else {
            val sortOrder = "${MediaStore.Images.Media.DATE_MODIFIED} DESC, ${MediaStore.Images.Media._ID} DESC"
            resolver.query(collection, projection, selection, selectionArgs, sortOrder)
        }

        val items = ArrayList<DevicePhoto>(limit)
        var hasMore = false

        cursor?.use { c ->
            val idIdx = c.getColumnIndexOrThrow(MediaStore.Images.Media._ID)
            val nameIdx = c.getColumnIndex(MediaStore.Images.Media.DISPLAY_NAME)
            val mimeIdx = c.getColumnIndex(MediaStore.Images.Media.MIME_TYPE)
            val sizeIdx = c.getColumnIndex(MediaStore.Images.Media.SIZE)
            val addedIdx = c.getColumnIndex(MediaStore.Images.Media.DATE_ADDED)
            val modIdx = c.getColumnIndex(MediaStore.Images.Media.DATE_MODIFIED)
            val bucketIdIdx = c.getColumnIndex(MediaStore.Images.Media.BUCKET_ID)
            val bucketNameIdx = c.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME)
            val widthIdx = c.getColumnIndex(MediaStore.Images.Media.WIDTH)
            val heightIdx = c.getColumnIndex(MediaStore.Images.Media.HEIGHT)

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
                val id = c.getLong(idIdx)
                val size = if (sizeIdx >= 0) c.getLong(sizeIdx) else 0L
                val name = if (nameIdx >= 0) c.getString(nameIdx).orEmpty().ifBlank { "photo_$id.jpg" } else "photo_$id.jpg"
                val mime = if (mimeIdx >= 0) c.getString(mimeIdx).orEmpty() else ""
                val added = if (addedIdx >= 0) c.getLong(addedIdx) else 0L
                val mod = if (modIdx >= 0) c.getLong(modIdx) else added
                val bId = if (bucketIdIdx >= 0) c.getString(bucketIdIdx).orEmpty() else ""
                val bName = if (bucketNameIdx >= 0) c.getString(bucketNameIdx).orEmpty() else ""
                val w = if (widthIdx >= 0) c.getInt(widthIdx) else 0
                val h = if (heightIdx >= 0) c.getInt(heightIdx) else 0
                val uri = ContentUris.withAppendedId(collection, id)
                items.add(
                    DevicePhoto(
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
                    ),
                )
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
        val resolver = context.contentResolver
        val collection = mediaCollectionUri()
        val projection = arrayOf(
            MediaStore.Images.Media._ID,
            MediaStore.Images.Media.DISPLAY_NAME,
            MediaStore.Images.Media.MIME_TYPE,
            MediaStore.Images.Media.SIZE,
            MediaStore.Images.Media.DATE_ADDED,
            MediaStore.Images.Media.DATE_MODIFIED,
            MediaStore.Images.Media.BUCKET_ID,
            MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
            MediaStore.Images.Media.WIDTH,
            MediaStore.Images.Media.HEIGHT,
        )

        val selection = if (albumId != ALL_ALBUMS_ID) {
            "${MediaStore.Images.Media.BUCKET_ID} = ?"
        } else {
            null
        }
        val selectionArgs = if (albumId != ALL_ALBUMS_ID) arrayOf(albumId) else null

        val cursor = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val args = Bundle().apply {
                putStringArray(
                    ContentResolver.QUERY_ARG_SORT_COLUMNS,
                    arrayOf(MediaStore.Images.Media.DATE_MODIFIED, MediaStore.Images.Media._ID),
                )
                putInt(ContentResolver.QUERY_ARG_SORT_DIRECTION, ContentResolver.QUERY_SORT_DIRECTION_DESCENDING)
                if (selection != null && selectionArgs != null) {
                    putString(ContentResolver.QUERY_ARG_SQL_SELECTION, selection)
                    putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, selectionArgs)
                }
            }
            resolver.query(collection, projection, args, null)
        } else {
            val sortOrder = "${MediaStore.Images.Media.DATE_MODIFIED} DESC, ${MediaStore.Images.Media._ID} DESC"
            resolver.query(collection, projection, selection, selectionArgs, sortOrder)
        }

        val items = ArrayList<DevicePhoto>()
        cursor?.use { c ->
            val idIdx = c.getColumnIndexOrThrow(MediaStore.Images.Media._ID)
            val nameIdx = c.getColumnIndex(MediaStore.Images.Media.DISPLAY_NAME)
            val mimeIdx = c.getColumnIndex(MediaStore.Images.Media.MIME_TYPE)
            val sizeIdx = c.getColumnIndex(MediaStore.Images.Media.SIZE)
            val addedIdx = c.getColumnIndex(MediaStore.Images.Media.DATE_ADDED)
            val modIdx = c.getColumnIndex(MediaStore.Images.Media.DATE_MODIFIED)
            val bucketIdIdx = c.getColumnIndex(MediaStore.Images.Media.BUCKET_ID)
            val bucketNameIdx = c.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME)
            val widthIdx = c.getColumnIndex(MediaStore.Images.Media.WIDTH)
            val heightIdx = c.getColumnIndex(MediaStore.Images.Media.HEIGHT)

            while (c.moveToNext()) {
                val id = c.getLong(idIdx)
                val size = if (sizeIdx >= 0) c.getLong(sizeIdx) else 0L
                val name = if (nameIdx >= 0) c.getString(nameIdx).orEmpty().ifBlank { "photo_$id.jpg" } else "photo_$id.jpg"
                val mime = if (mimeIdx >= 0) c.getString(mimeIdx).orEmpty() else ""
                val added = if (addedIdx >= 0) c.getLong(addedIdx) else 0L
                val mod = if (modIdx >= 0) c.getLong(modIdx) else added
                val bId = if (bucketIdIdx >= 0) c.getString(bucketIdIdx).orEmpty() else ""
                val bName = if (bucketNameIdx >= 0) c.getString(bucketNameIdx).orEmpty() else ""
                val w = if (widthIdx >= 0) c.getInt(widthIdx) else 0
                val h = if (heightIdx >= 0) c.getInt(heightIdx) else 0
                val uri = ContentUris.withAppendedId(collection, id)
                items.add(
                    DevicePhoto(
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
                    ),
                )
            }
        }

        items
    }

    private fun mediaCollectionUri(): Uri {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL)
        } else {
            MediaStore.Images.Media.EXTERNAL_CONTENT_URI
        }
    }

    companion object {
        const val ALL_ALBUMS_ID = "__all__"
        const val PAGE_SIZE = 90
    }
}
