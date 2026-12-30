package dev.photovault.app

import android.app.Application
import coil3.ImageLoader
import coil3.PlatformContext
import coil3.SingletonImageLoader
import coil3.disk.DiskCache
import coil3.memory.MemoryCache
import coil3.network.okhttp.OkHttpNetworkFetcherFactory
import coil3.request.crossfade
import dev.photovault.app.media.MediaStoreVideoThumbnailFetcher
import dev.photovault.app.work.UploadWorker
import okio.Path.Companion.toOkioPath

class PhotoVaultApp : Application(), SingletonImageLoader.Factory {

    lateinit var container: AppContainer
        private set

    override fun onCreate() {
        super.onCreate()
        container = AppContainer(this)
        UploadWorker.ensureNotificationChannel(this)
    }

    override fun newImageLoader(context: PlatformContext): ImageLoader {
        return ImageLoader.Builder(context)
            .memoryCache {
                MemoryCache.Builder()
                    .maxSizePercent(context, 0.25)
                    .build()
            }
            .diskCache {
                DiskCache.Builder()
                    .directory(cacheDir.resolve("image_cache").toOkioPath())
                    .maxSizeBytes(192L * 1024L * 1024L)
                    .build()
            }
            .components {
                add(MediaStoreVideoThumbnailFetcher.Factory(this@PhotoVaultApp))
                add(OkHttpNetworkFetcherFactory(callFactory = { container.apiClient.r2HttpClient }))
            }
            .crossfade(true)
            .build()
    }
}
