package dev.photovault.app;

import android.Manifest;
import android.content.ContentResolver;
import android.content.ContentUris;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.graphics.Bitmap;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.provider.MediaStore;
import android.util.Size;
import androidx.core.content.ContextCompat;
import com.getcapacitor.Bridge;
import com.getcapacitor.JSArray;
import com.getcapacitor.JSObject;
import com.getcapacitor.Plugin;
import com.getcapacitor.PluginCall;
import com.getcapacitor.PluginMethod;
import com.getcapacitor.annotation.CapacitorPlugin;
import com.getcapacitor.annotation.Permission;
import com.getcapacitor.annotation.PermissionCallback;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.LinkedBlockingDeque;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

@CapacitorPlugin(
    name = "DeviceGallery",
    permissions = {
        @Permission(
            alias = "mediaImages34",
            strings = {
                Manifest.permission.READ_MEDIA_IMAGES,
                Manifest.permission.READ_MEDIA_VISUAL_USER_SELECTED,
                Manifest.permission.ACCESS_MEDIA_LOCATION,
            }
        ),
        @Permission(
            alias = "mediaImages33",
            strings = {
                Manifest.permission.READ_MEDIA_IMAGES,
                Manifest.permission.ACCESS_MEDIA_LOCATION,
            }
        ),
        @Permission(
            alias = "storageLegacy",
            strings = {
                Manifest.permission.READ_EXTERNAL_STORAGE,
            }
        ),
        @Permission(
            alias = "storageWithLocation",
            strings = {
                Manifest.permission.READ_EXTERNAL_STORAGE,
                Manifest.permission.ACCESS_MEDIA_LOCATION,
            }
        ),
    }
)
public class DeviceGalleryPlugin extends Plugin {

    private static final String THUMB_DIR = "pv_thumbs";
    private static final String SELECTED_DIR = "pv_selected";
    private static final int DEFAULT_GRID_THUMB_SIZE = 256;
    private static final int DEFAULT_PREVIEW_SIZE = 1280;
    private static final long MAX_SELECTED_AGE_MS = 24L * 60L * 60L * 1000L;
    private static final long ALBUM_CACHE_TTL_MS = 30_000L;

    // Dedicated query executor so thumbnail floods never block album/list/original queries.
    private final ExecutorService queryExecutor = Executors.newFixedThreadPool(2);
    // LIFO deque ensures the most recently scrolled-into-view thumbnails always decode first.
    private final LifoBlockingDeque<Runnable> thumbQueue = new LifoBlockingDeque<>(256);
    private final ThreadPoolExecutor thumbExecutor = new ThreadPoolExecutor(
        Math.max(2, Math.min(4, Runtime.getRuntime().availableProcessors() / 2)),
        Math.max(2, Math.min(4, Runtime.getRuntime().availableProcessors() / 2)),
        30L,
        TimeUnit.SECONDS,
        thumbQueue,
        new ThreadPoolExecutor.DiscardOldestPolicy()
    );
    private final ConcurrentHashMap<String, Object> thumbLocks = new ConcurrentHashMap<>();

    private volatile JSObject cachedAlbumsResponse;
    private volatile long cachedAlbumsAtMs = 0L;

    @Override
    public void load() {
        super.load();
        queryExecutor.execute(this::cleanupOldSelectedFiles);
    }

    @Override
    protected void handleOnDestroy() {
        super.handleOnDestroy();
        thumbExecutor.shutdownNow();
        queryExecutor.shutdownNow();
    }

    @PluginMethod
    public void checkMediaPermission(PluginCall call) {
        JSObject res = new JSObject();
        res.put("status", currentMediaStatus());
        res.put("hasMediaLocation", hasMediaLocationPermission());
        call.resolve(res);
    }

    @PluginMethod
    public void requestMediaPermission(PluginCall call) {
        String alias;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            alias = "mediaImages34";
        } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            alias = "mediaImages33";
        } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            alias = "storageWithLocation";
        } else {
            alias = "storageLegacy";
        }
        requestPermissionForAlias(alias, call, "onMediaPermissionResult");
    }

    @PermissionCallback
    private void onMediaPermissionResult(PluginCall call) {
        JSObject res = new JSObject();
        res.put("status", currentMediaStatus());
        res.put("hasMediaLocation", hasMediaLocationPermission());
        call.resolve(res);
    }

    @PluginMethod
    public void getAlbums(PluginCall call) {
        if ("denied".equals(currentMediaStatus())) {
            call.reject("Media permission denied", "permission_denied");
            return;
        }
        final boolean forceRefresh = Boolean.TRUE.equals(call.getBoolean("refresh", false));
        JSObject cached = cachedAlbumsResponse;
        if (!forceRefresh && cached != null && (System.currentTimeMillis() - cachedAlbumsAtMs) < ALBUM_CACHE_TTL_MS) {
            call.resolve(cached);
            return;
        }
        queryExecutor.execute(() -> {
            try {
                ContentResolver resolver = getContext().getContentResolver();
                String[] projection = new String[] {
                    MediaStore.Images.Media.BUCKET_ID,
                    MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
                    MediaStore.Images.Media._ID,
                };
                String sortOrder = MediaStore.Images.Media.DATE_MODIFIED + " DESC";
                Map<String, AlbumAccumulator> albums = new LinkedHashMap<>();
                int total = 0;

                try (Cursor cursor = resolver.query(
                    MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                    projection,
                    null,
                    null,
                    sortOrder
                )) {
                    if (cursor != null) {
                        int bucketIdCol = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_ID);
                        int bucketNameCol = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME);
                        int idCol = cursor.getColumnIndexOrThrow(MediaStore.Images.Media._ID);

                        while (cursor.moveToNext()) {
                            total++;
                            String bucketId = bucketIdCol >= 0 ? cursor.getString(bucketIdCol) : null;
                            if (bucketId == null || bucketId.isEmpty()) {
                                continue;
                            }
                            String bucketName = bucketNameCol >= 0 ? cursor.getString(bucketNameCol) : null;
                            if (bucketName == null || bucketName.isEmpty()) {
                                bucketName = "Unknown";
                            }
                            long coverId = cursor.getLong(idCol);
                            AlbumAccumulator acc = albums.get(bucketId);
                            if (acc == null) {
                                acc = new AlbumAccumulator(bucketId, bucketName, coverId);
                                albums.put(bucketId, acc);
                            }
                            acc.count++;
                        }
                    }
                }

                JSArray list = new JSArray();
                for (AlbumAccumulator acc : albums.values()) {
                    JSObject obj = new JSObject();
                    obj.put("id", acc.id);
                    obj.put("name", acc.name);
                    obj.put("count", acc.count);
                    obj.put("coverId", String.valueOf(acc.coverId));
                    list.put(obj);
                }

                JSObject res = new JSObject();
                res.put("totalCount", total);
                res.put("albums", list);
                cachedAlbumsResponse = res;
                cachedAlbumsAtMs = System.currentTimeMillis();
                call.resolve(res);
            } catch (Exception e) {
                call.reject("Failed to load albums: " + e.getMessage(), e);
            }
        });
    }

    @PluginMethod
    public void listPhotos(PluginCall call) {
        if ("denied".equals(currentMediaStatus())) {
            call.reject("Media permission denied", "permission_denied");
            return;
        }
        final String bucketId = call.getString("bucketId");
        final int limit = Math.max(1, Math.min(call.getInt("limit", 60), 200));
        final int offset = Math.max(0, call.getInt("offset", 0));
        final int thumbSize = Math.max(120, Math.min(call.getInt("thumbSize", DEFAULT_GRID_THUMB_SIZE), 512));

        queryExecutor.execute(() -> {
            try {
                File thumbDir = new File(getContext().getCacheDir(), THUMB_DIR);
                ContentResolver resolver = getContext().getContentResolver();
                String[] projection = new String[] {
                    MediaStore.Images.Media._ID,
                    MediaStore.Images.Media.DISPLAY_NAME,
                    MediaStore.Images.Media.MIME_TYPE,
                    MediaStore.Images.Media.SIZE,
                    MediaStore.Images.Media.WIDTH,
                    MediaStore.Images.Media.HEIGHT,
                    MediaStore.Images.Media.DATE_MODIFIED,
                    MediaStore.Images.Media.BUCKET_ID,
                    MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
                };

                String selection = null;
                String[] selectionArgs = null;
                if (bucketId != null && !bucketId.isEmpty()) {
                    selection = MediaStore.Images.Media.BUCKET_ID + " = ?";
                    selectionArgs = new String[] { bucketId };
                }

                Cursor cursor = null;
                boolean paginatedInQuery = false;
                try {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                        Bundle args = new Bundle();
                        if (selection != null) {
                            args.putString(ContentResolver.QUERY_ARG_SQL_SELECTION, selection);
                            args.putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, selectionArgs);
                        }
                        args.putStringArray(
                            ContentResolver.QUERY_ARG_SORT_COLUMNS,
                            new String[] { MediaStore.Images.Media.DATE_MODIFIED, MediaStore.Images.Media._ID }
                        );
                        args.putInt(ContentResolver.QUERY_ARG_SORT_DIRECTION, ContentResolver.QUERY_SORT_DIRECTION_DESCENDING);
                        args.putInt(ContentResolver.QUERY_ARG_LIMIT, limit + 1);
                        args.putInt(ContentResolver.QUERY_ARG_OFFSET, offset);
                        cursor = resolver.query(
                            MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                            projection,
                            args,
                            null
                        );
                        paginatedInQuery = true;
                    } else {
                        String sortOrder = MediaStore.Images.Media.DATE_MODIFIED + " DESC, " + MediaStore.Images.Media._ID + " DESC";
                        cursor = resolver.query(
                            MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                            projection,
                            selection,
                            selectionArgs,
                            sortOrder
                        );
                    }

                    JSArray photos = new JSArray();
                    boolean hasMore = false;

                    if (cursor != null) {
                        int idCol = cursor.getColumnIndexOrThrow(MediaStore.Images.Media._ID);
                        int nameCol = cursor.getColumnIndex(MediaStore.Images.Media.DISPLAY_NAME);
                        int mimeCol = cursor.getColumnIndex(MediaStore.Images.Media.MIME_TYPE);
                        int sizeCol = cursor.getColumnIndex(MediaStore.Images.Media.SIZE);
                        int widthCol = cursor.getColumnIndex(MediaStore.Images.Media.WIDTH);
                        int heightCol = cursor.getColumnIndex(MediaStore.Images.Media.HEIGHT);
                        int dateCol = cursor.getColumnIndex(MediaStore.Images.Media.DATE_MODIFIED);
                        int bIdCol = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_ID);
                        int bNameCol = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME);

                        if (!paginatedInQuery) {
                            if (offset > 0 && !cursor.moveToPosition(offset - 1)) {
                                JSObject res = new JSObject();
                                res.put("photos", photos);
                                res.put("hasMore", false);
                                call.resolve(res);
                                return;
                            }
                        }

                        int count = 0;
                        while (cursor.moveToNext()) {
                            if (count >= limit) {
                                hasMore = true;
                                break;
                            }
                            long id = cursor.getLong(idCol);
                            long size = sizeCol >= 0 ? cursor.getLong(sizeCol) : 0L;
                            String name = nameCol >= 0 ? cursor.getString(nameCol) : null;
                            if (name == null || name.isEmpty()) {
                                name = "photo_" + id + ".jpg";
                            }
                            String mime = mimeCol >= 0 ? cursor.getString(mimeCol) : null;
                            if (mime == null || mime.isEmpty()) {
                                mime = "image/jpeg";
                            }
                            int width = widthCol >= 0 ? cursor.getInt(widthCol) : 0;
                            int height = heightCol >= 0 ? cursor.getInt(heightCol) : 0;
                            long dateModified = dateCol >= 0 ? cursor.getLong(dateCol) : 0L;
                            String bId = bIdCol >= 0 ? cursor.getString(bIdCol) : "";
                            String bName = bNameCol >= 0 ? cursor.getString(bNameCol) : "";

                            Uri contentUri = ContentUris.withAppendedId(
                                MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                                id
                            );

                            JSObject item = new JSObject();
                            item.put("id", String.valueOf(id));
                            item.put("name", name);
                            item.put("mimeType", mime);
                            item.put("size", size);
                            item.put("width", width);
                            item.put("height", height);
                            item.put("dateModified", dateModified);
                            item.put("bucketId", bId != null ? bId : "");
                            item.put("bucketName", bName != null ? bName : "");
                            item.put("previewUrl", toCapacitorContentUrl(contentUri));
                            File cachedThumb = new File(thumbDir, id + "_" + thumbSize + ".jpg");
                            if (cachedThumb.exists() && cachedThumb.length() > 0) {
                                item.put("thumbUrl", toCapacitorFileUrl(cachedThumb));
                            }
                            photos.put(item);
                            count++;
                        }
                    }

                    JSObject res = new JSObject();
                    res.put("photos", photos);
                    res.put("hasMore", hasMore);
                    call.resolve(res);
                } finally {
                    if (cursor != null) {
                        cursor.close();
                    }
                }
            } catch (Exception e) {
                call.reject("Failed to list photos: " + e.getMessage(), e);
            }
        });
    }

    @PluginMethod
    public void getThumbnail(PluginCall call) {
        final String idStr = call.getString("id");
        final int sizePx = Math.max(120, Math.min(call.getInt("size", DEFAULT_GRID_THUMB_SIZE), DEFAULT_PREVIEW_SIZE));
        if (idStr == null || idStr.isEmpty()) {
            call.reject("id is required");
            return;
        }
        final long id;
        try {
            id = Long.parseLong(idStr);
        } catch (NumberFormatException e) {
            call.reject("invalid id");
            return;
        }

        // Fast-path: return cached thumbnail immediately without queuing onto thumbExecutor.
        File dir = new File(getContext().getCacheDir(), THUMB_DIR);
        File thumbFile = new File(dir, id + "_" + sizePx + ".jpg");
        if (thumbFile.exists() && thumbFile.length() > 0) {
            JSObject res = new JSObject();
            res.put("url", toCapacitorFileUrl(thumbFile));
            call.resolve(res);
            return;
        }

        final String lockKey = id + "_" + sizePx;
        final int quality = sizePx >= 800 ? 82 : 70;

        thumbExecutor.execute(() -> {
            Object lock = thumbLocks.computeIfAbsent(lockKey, k -> new Object());
            try {
                synchronized (lock) {
                    if (!dir.exists() && !dir.mkdirs()) {
                        call.reject("Unable to create thumbnail cache directory");
                        return;
                    }
                    if (!thumbFile.exists() || thumbFile.length() == 0) {
                        Bitmap bitmap = loadThumbnailBitmap(id, sizePx);
                        if (bitmap == null) {
                            call.reject("Unable to generate thumbnail", "thumbnail_unavailable");
                            return;
                        }
                        File tmpFile = new File(dir, lockKey + ".tmp");
                        try (FileOutputStream fos = new FileOutputStream(tmpFile)) {
                            bitmap.compress(Bitmap.CompressFormat.JPEG, quality, fos);
                        } finally {
                            bitmap.recycle();
                        }
                        if (!tmpFile.renameTo(thumbFile)) {
                            //noinspection ResultOfMethodCallIgnored
                            tmpFile.delete();
                            if (!thumbFile.exists() || thumbFile.length() == 0) {
                                call.reject("Unable to write thumbnail cache");
                                return;
                            }
                        }
                    }
                }

                JSObject res = new JSObject();
                res.put("url", toCapacitorFileUrl(thumbFile));
                call.resolve(res);
            } catch (Exception e) {
                call.reject("Thumbnail error: " + e.getMessage(), e);
            } finally {
                thumbLocks.remove(lockKey, lock);
            }
        });
    }

    @PluginMethod
    public void prepareOriginals(PluginCall call) {
        JSArray idsArr = call.getArray("ids");
        if (idsArr == null || idsArr.length() == 0) {
            JSObject res = new JSObject();
            res.put("files", new JSArray());
            call.resolve(res);
            return;
        }

        final List<Long> ids = new ArrayList<>(idsArr.length());
        try {
            for (int i = 0; i < idsArr.length(); i++) {
                ids.add(Long.parseLong(idsArr.getString(i)));
            }
        } catch (Exception e) {
            call.reject("Invalid photo id list", e);
            return;
        }

        queryExecutor.execute(() -> {
            try {
                ContentResolver resolver = getContext().getContentResolver();
                File dir = new File(getContext().getCacheDir(), SELECTED_DIR);
                if (!dir.exists() && !dir.mkdirs()) {
                    call.reject("Unable to create temp cache directory");
                    return;
                }

                JSArray files = new JSArray();
                byte[] buffer = new byte[16 * 1024];

                for (long id : ids) {
                    Uri baseUri = ContentUris.withAppendedId(
                        MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                        id
                    );
                    PhotoMeta meta = queryPhotoMeta(resolver, baseUri, id);
                    if (meta == null) {
                        continue;
                    }

                    Uri readUri = baseUri;
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && hasMediaLocationPermission()) {
                        try {
                            readUri = MediaStore.setRequireOriginal(baseUri);
                        } catch (Exception ignored) {
                            readUri = baseUri;
                        }
                    }

                    String safeName = sanitizeFilename(meta.name);
                    File outFile = new File(dir, id + "_" + safeName);

                    boolean needCopy = !outFile.exists() || (meta.size > 0 && outFile.length() != meta.size);
                    if (needCopy) {
                        InputStream in = null;
                        try {
                            in = openOriginalStream(resolver, readUri, baseUri);
                            if (in == null) {
                                continue;
                            }
                            try (OutputStream out = new FileOutputStream(outFile)) {
                                int read;
                                while ((read = in.read(buffer)) != -1) {
                                    out.write(buffer, 0, read);
                                }
                            }
                        } finally {
                            if (in != null) {
                                try {
                                    in.close();
                                } catch (IOException ignored) {}
                            }
                        }
                    }

                    JSObject item = new JSObject();
                    item.put("id", String.valueOf(id));
                    item.put("name", meta.name);
                    item.put("mimeType", meta.mimeType);
                    item.put("size", outFile.length());
                    item.put("dateModified", meta.dateModified);
                    item.put("bucketName", meta.bucketName);
                    item.put("url", toCapacitorFileUrl(outFile));
                    files.put(item);
                }

                JSObject res = new JSObject();
                res.put("files", files);
                call.resolve(res);
            } catch (Exception e) {
                call.reject("Failed to prepare originals: " + e.getMessage(), e);
            }
        });
    }

    private InputStream openOriginalStream(ContentResolver resolver, Uri preferred, Uri fallback) throws IOException {
        try {
            return resolver.openInputStream(preferred);
        } catch (SecurityException | UnsupportedOperationException e) {
            if (!preferred.equals(fallback)) {
                return resolver.openInputStream(fallback);
            }
            throw e;
        }
    }

    private PhotoMeta queryPhotoMeta(ContentResolver resolver, Uri uri, long id) {
        String[] projection = new String[] {
            MediaStore.Images.Media.DISPLAY_NAME,
            MediaStore.Images.Media.MIME_TYPE,
            MediaStore.Images.Media.SIZE,
            MediaStore.Images.Media.DATE_MODIFIED,
            MediaStore.Images.Media.BUCKET_DISPLAY_NAME,
        };
        try (Cursor cursor = resolver.query(uri, projection, null, null, null)) {
            if (cursor != null && cursor.moveToFirst()) {
                int nameCol = cursor.getColumnIndex(MediaStore.Images.Media.DISPLAY_NAME);
                int mimeCol = cursor.getColumnIndex(MediaStore.Images.Media.MIME_TYPE);
                int sizeCol = cursor.getColumnIndex(MediaStore.Images.Media.SIZE);
                int dateCol = cursor.getColumnIndex(MediaStore.Images.Media.DATE_MODIFIED);
                int bNameCol = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME);

                String name = nameCol >= 0 ? cursor.getString(nameCol) : null;
                if (name == null || name.isEmpty()) name = "photo_" + id + ".jpg";
                String mime = mimeCol >= 0 ? cursor.getString(mimeCol) : null;
                if (mime == null || mime.isEmpty()) mime = "image/jpeg";
                long size = sizeCol >= 0 ? cursor.getLong(sizeCol) : 0L;
                long dateMod = dateCol >= 0 ? cursor.getLong(dateCol) : 0L;
                String bucket = bNameCol >= 0 ? cursor.getString(bNameCol) : "";

                return new PhotoMeta(name, mime, size, dateMod, bucket != null ? bucket : "");
            }
        }
        return null;
    }

    @SuppressWarnings("deprecation")
    private Bitmap loadThumbnailBitmap(long id, int sizePx) throws IOException {
        ContentResolver resolver = getContext().getContentResolver();
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            Uri uri = ContentUris.withAppendedId(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, id);
            return resolver.loadThumbnail(uri, new Size(sizePx, sizePx), null);
        }
        return MediaStore.Images.Thumbnails.getThumbnail(
            resolver,
            id,
            MediaStore.Images.Thumbnails.MINI_KIND,
            null
        );
    }

    private String currentMediaStatus() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            if (isGranted(Manifest.permission.READ_MEDIA_IMAGES)) {
                return "granted";
            }
            if (isGranted(Manifest.permission.READ_MEDIA_VISUAL_USER_SELECTED)) {
                return "limited";
            }
            return "denied";
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            return isGranted(Manifest.permission.READ_MEDIA_IMAGES) ? "granted" : "denied";
        }
        return isGranted(Manifest.permission.READ_EXTERNAL_STORAGE) ? "granted" : "denied";
    }

    private boolean hasMediaLocationPermission() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            return true;
        }
        return isGranted(Manifest.permission.ACCESS_MEDIA_LOCATION);
    }

    private boolean isGranted(String permission) {
        return ContextCompat.checkSelfPermission(getContext(), permission) == PackageManager.PERMISSION_GRANTED;
    }

    private String toCapacitorFileUrl(File file) {
        return getBridge().getLocalUrl() + Bridge.CAPACITOR_FILE_START + file.getAbsolutePath();
    }

    private String toCapacitorContentUrl(Uri contentUri) {
        String s = contentUri.toString();
        if (s.startsWith("content://")) {
            return getBridge().getLocalUrl() + Bridge.CAPACITOR_CONTENT_START + "/" + s.substring("content://".length());
        }
        return s;
    }

    private static String sanitizeFilename(String name) {
        String base = name.replace('\\', '_').replace('/', '_');
        base = base.replaceAll("[^a-zA-Z0-9._-]", "_");
        if (base.isEmpty() || ".".equals(base) || "..".equals(base)) {
            return "photo.jpg";
        }
        return base;
    }

    private void cleanupOldSelectedFiles() {
        long cutoff = System.currentTimeMillis() - MAX_SELECTED_AGE_MS;
        File selectedDir = new File(getContext().getCacheDir(), SELECTED_DIR);
        File[] files = selectedDir.listFiles();
        if (files != null) {
            for (File f : files) {
                if (f.lastModified() < cutoff) {
                    //noinspection ResultOfMethodCallIgnored
                    f.delete();
                }
            }
        }
    }

    private static final class LifoBlockingDeque<E> extends LinkedBlockingDeque<E> {
        LifoBlockingDeque(int capacity) {
            super(capacity);
        }

        @Override
        public boolean offer(E e) {
            return super.offerFirst(e);
        }

        @Override
        public E remove() {
            return super.removeLast();
        }
    }

    private static final class AlbumAccumulator {
        final String id;
        final String name;
        final long coverId;
        int count = 0;

        AlbumAccumulator(String id, String name, long coverId) {
            this.id = id;
            this.name = name;
            this.coverId = coverId;
        }
    }

    private static final class PhotoMeta {
        final String name;
        final String mimeType;
        final long size;
        final long dateModified;
        final String bucketName;

        PhotoMeta(String name, String mimeType, long size, long dateModified, String bucketName) {
            this.name = name;
            this.mimeType = mimeType;
            this.size = size;
            this.dateModified = dateModified;
            this.bucketName = bucketName;
        }
    }
}
