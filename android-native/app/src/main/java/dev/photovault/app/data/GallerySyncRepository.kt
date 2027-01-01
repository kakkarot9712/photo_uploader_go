package dev.photovault.app.data

import dev.photovault.app.core.model.GalleryScanResponse
import dev.photovault.app.core.model.GalleryStatusSnapshot
import dev.photovault.app.core.model.WarmCacheResponse
import dev.photovault.app.core.network.PhotoVaultApiClient
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

class GallerySyncRepository(
    private val apiClient: PhotoVaultApiClient,
) {
    private val _status = MutableStateFlow<GalleryStatusSnapshot?>(null)
    val status: StateFlow<GalleryStatusSnapshot?> = _status.asStateFlow()

    suspend fun refresh(): Result<GalleryStatusSnapshot> = runCatching {
        apiClient.getGalleryStatus().also { _status.value = it }
    }

    suspend fun triggerScan(): Result<GalleryScanResponse> = runCatching {
        apiClient.triggerGalleryScan().also { _status.value = it.status }
    }

    suspend fun warmCache(): Result<WarmCacheResponse> = runCatching {
        apiClient.warmGalleryCache()
    }

    fun applyStatus(snapshot: GalleryStatusSnapshot) {
        _status.value = snapshot
    }

    fun clear() {
        _status.value = null
    }
}
