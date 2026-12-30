package dev.photovault.app.data

import dev.photovault.app.core.model.AppMetaResponse
import dev.photovault.app.core.network.PhotoVaultApiClient
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

class MetaRepository(
    private val apiClient: PhotoVaultApiClient,
) {
    private val _meta = MutableStateFlow<AppMetaResponse?>(null)
    val meta: StateFlow<AppMetaResponse?> = _meta.asStateFlow()

    suspend fun refresh(): Result<AppMetaResponse> = runCatching {
        apiClient.getMeta().also { _meta.value = it }
    }

    fun clear() {
        _meta.value = null
    }
}
