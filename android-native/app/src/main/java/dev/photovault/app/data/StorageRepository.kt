package dev.photovault.app.data

import dev.photovault.app.core.model.UsageReport
import dev.photovault.app.core.network.PhotoVaultApiClient
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

class StorageRepository(
    private val apiClient: PhotoVaultApiClient,
) {
    private val _usage = MutableStateFlow<UsageReport?>(null)
    val usage: StateFlow<UsageReport?> = _usage.asStateFlow()

    suspend fun refresh(forceRefresh: Boolean = false): Result<UsageReport> = runCatching {
        apiClient.getStorageUsage(refresh = forceRefresh).also { _usage.value = it }
    }

    fun clear() {
        _usage.value = null
    }
}
