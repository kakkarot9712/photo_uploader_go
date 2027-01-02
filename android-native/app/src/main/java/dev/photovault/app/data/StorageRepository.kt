package dev.photovault.app.data

import dev.photovault.app.core.model.MemoryFlushResponse
import dev.photovault.app.core.model.StagingFlushResponse
import dev.photovault.app.core.model.StagingStatusResponse
import dev.photovault.app.core.model.StagingVerifyResponse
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

    private val _staging = MutableStateFlow<StagingStatusResponse?>(null)
    val staging: StateFlow<StagingStatusResponse?> = _staging.asStateFlow()

    suspend fun refresh(forceRefresh: Boolean = false): Result<UsageReport> = runCatching {
        apiClient.getStorageUsage(refresh = forceRefresh).also { _usage.value = it }
    }

    suspend fun refreshStaging(): Result<StagingStatusResponse> = runCatching {
        apiClient.getStagingStatus().also { _staging.value = it }
    }

    suspend fun flushMemory(clearRcloneCache: Boolean = false): Result<MemoryFlushResponse> = runCatching {
        apiClient.flushMemory(clearRcloneCache = clearRcloneCache).also { resp ->
            val current = _staging.value
            if (current != null && resp.memory != null) {
                _staging.value = current.copy(memory = resp.memory)
            }
        }
    }

    suspend fun flushStaging(): Result<StagingFlushResponse> = runCatching {
        apiClient.flushStaging().also { resp ->
            if (resp.status != null) {
                _staging.value = resp.status
            }
        }
    }

    suspend fun verifyStaging(): Result<StagingVerifyResponse> = runCatching {
        apiClient.verifyStaging().also { resp ->
            if (resp.status != null) {
                _staging.value = resp.status
            }
        }
    }

    fun applyUsage(report: UsageReport) {
        _usage.value = report
    }

    fun applyStaging(status: StagingStatusResponse) {
        _staging.value = status
    }

    fun clear() {
        _usage.value = null
        _staging.value = null
    }
}
