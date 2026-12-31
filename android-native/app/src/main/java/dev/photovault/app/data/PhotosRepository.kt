package dev.photovault.app.data

import dev.photovault.app.core.model.DeleteFolderResponse
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.core.network.PhotoVaultApiClient
import dev.photovault.app.core.storage.FolderCacheState
import dev.photovault.app.core.storage.SessionPreferences
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

/**
 * Pure cache transformation helpers for R2 folder prefixes.
 */
object FolderCacheLogic {
    fun normalizeParent(parent: String): String =
        UploadPolicy.normalizeFolderPrefix(parent).getOrDefault("")

    fun ancestorPrefixes(folder: String): List<String> {
        val normalized = normalizeParent(folder)
        if (normalized.isEmpty()) return emptyList()
        val parts = normalized.trimEnd('/').split('/').filter { it.isNotEmpty() }
        val out = ArrayList<String>(parts.size)
        val acc = StringBuilder()
        for (part in parts) {
            acc.append(part).append('/')
            out.add(acc.toString())
        }
        return out
    }

    fun directChildren(parent: String, allFolders: Set<String>): List<String> {
        val normParent = normalizeParent(parent)
        val children = LinkedHashSet<String>()
        for (raw in allFolders) {
            val f = normalizeParent(raw)
            if (f.isEmpty() || f == normParent || !f.startsWith(normParent)) continue
            val rest = f.removePrefix(normParent)
            val slashIdx = rest.indexOf('/')
            if (slashIdx > 0) {
                children.add(normParent + rest.substring(0, slashIdx + 1))
            }
        }
        return children.sorted()
    }

    fun isParentSynced(state: FolderCacheState, parent: String): Boolean {
        val normParent = normalizeParent(parent)
        return normParent in state.syncedParents
    }

    fun addLocalFolder(state: FolderCacheState, normalizedFolder: String): FolderCacheState {
        if (normalizedFolder.isEmpty()) return state
        val ancestors = ancestorPrefixes(normalizedFolder)
        val nextFolders = LinkedHashSet(state.folders).apply { addAll(ancestors) }
        val nextLocal = LinkedHashSet(state.localCreatedFolders).apply { add(normalizedFolder) }
        // A brand-new local folder has no remote children yet, so mark it synced
        // to avoid firing an unnecessary R2 ListObjectsV2 call when selecting it.
        val nextSynced = LinkedHashSet(state.syncedParents).apply { add(normalizedFolder) }
        return state.copy(
            folders = nextFolders,
            syncedParents = nextSynced,
            localCreatedFolders = nextLocal,
        )
    }

    fun removeFolder(state: FolderCacheState, normalizedFolder: String): FolderCacheState {
        if (normalizedFolder.isEmpty()) return state
        return state.copy(
            folders = state.folders.filterNot { it.startsWith(normalizedFolder) }.toSet(),
            syncedParents = state.syncedParents.filterNot { it.startsWith(normalizedFolder) }.toSet(),
            localCreatedFolders = state.localCreatedFolders.filterNot { it.startsWith(normalizedFolder) }.toSet(),
        )
    }

    fun applyRemoteRefresh(
        state: FolderCacheState,
        parent: String,
        remoteChildren: Collection<String>,
        syncedAtMs: Long,
    ): FolderCacheState {
        val normParent = normalizeParent(parent)
        val normalizedRemote = remoteChildren
            .mapNotNull { UploadPolicy.normalizeFolderPrefix(it).getOrNull() }
            .filter { it.isNotEmpty() && it.startsWith(normParent) && it != normParent }
            .toSet()

        // Any direct child of `parent` returned by R2 graduates out of localCreatedFolders.
        val nextLocal = state.localCreatedFolders.filterNot { it in normalizedRemote }.toSet()

        // Compute direct children that must survive because they are local-only (or have local-only descendants).
        val preservedLocalPrefixes = LinkedHashSet<String>()
        for (local in nextLocal) {
            preservedLocalPrefixes.addAll(ancestorPrefixes(local))
        }

        // Remove stale remote-only direct children (and their subtrees) under `normParent`.
        val previousDirect = directChildren(normParent, state.folders)
        val removedPrefixes = previousDirect.filter { child ->
            child !in normalizedRemote && child !in preservedLocalPrefixes
        }

        val nextFolders = LinkedHashSet<String>()
        for (f in state.folders) {
            if (removedPrefixes.none { f.startsWith(it) }) {
                nextFolders.add(f)
            }
        }
        nextFolders.addAll(normalizedRemote)
        nextFolders.addAll(preservedLocalPrefixes)

        val nextSynced = LinkedHashSet<String>()
        for (s in state.syncedParents) {
            if (removedPrefixes.none { s.startsWith(it) }) {
                nextSynced.add(s)
            }
        }
        nextSynced.add(normParent)

        return state.copy(
            folders = nextFolders,
            syncedParents = nextSynced,
            localCreatedFolders = nextLocal,
            lastSyncedAtMs = syncedAtMs,
        )
    }
}

/**
 * Folder-only repository backed by an on-device DataStore cache.
 * Never fetches photo/asset entries from R2, and only hits the network once per
 * folder prefix or when the user explicitly requests a manual refresh sync.
 */
class PhotosRepository(
    private val apiClient: PhotoVaultApiClient,
    private val preferences: SessionPreferences,
) {
    private val syncMutex = Mutex()

    val folderCache: StateFlow<FolderCacheState> = preferences.folderCache

    suspend fun syncFolders(
        parent: String,
        forceRefresh: Boolean = false,
    ): Result<List<String>> = syncMutex.withLock {
        runCatching {
            preferences.ensureLoaded()
            val normParent = FolderCacheLogic.normalizeParent(parent)
            val current = preferences.folderCache.value
            if (!forceRefresh && FolderCacheLogic.isParentSynced(current, normParent)) {
                return@runCatching FolderCacheLogic.directChildren(normParent, current.folders)
            }

            val collected = LinkedHashSet<String>()
            var cursor: String? = null
            var pages = 0
            val folderParam = normParent.ifEmpty { null }

            while (pages < 10) {
                val resp = apiClient.listFolders(
                    limit = 1000,
                    cursor = cursor,
                    folder = folderParam,
                )
                collected.addAll(resp.folders)
                val next = resp.nextContinuationToken
                if (!resp.hasMore || next.isNullOrBlank()) break
                cursor = next
                pages++
            }

            val updated = FolderCacheLogic.applyRemoteRefresh(
                state = preferences.folderCache.value,
                parent = normParent,
                remoteChildren = collected,
                syncedAtMs = System.currentTimeMillis(),
            )
            preferences.setFolderCache(updated)
            FolderCacheLogic.directChildren(normParent, updated.folders)
        }
    }

    suspend fun addLocalFolder(rawFolder: String): Result<String> = syncMutex.withLock {
        runCatching {
            preferences.ensureLoaded()
            val normalized = UploadPolicy.normalizeFolderPrefix(rawFolder).getOrThrow()
            if (normalized.isNotEmpty()) {
                val updated = FolderCacheLogic.addLocalFolder(preferences.folderCache.value, normalized)
                preferences.setFolderCache(updated)
            }
            normalized
        }
    }

    suspend fun deleteFolder(rawFolder: String, isLocalOnly: Boolean): Result<DeleteFolderResponse> = syncMutex.withLock {
        runCatching {
            preferences.ensureLoaded()
            val normalized = UploadPolicy.normalizeFolderPrefix(rawFolder).getOrThrow()
            if (normalized.isEmpty()) {
                throw IllegalArgumentException("Cannot delete root folder.")
            }
            val resp = if (isLocalOnly) {
                DeleteFolderResponse(ok = true, folder = normalized, deletedCount = 0)
            } else {
                apiClient.deleteFolder(normalized)
            }
            if (resp.failedCount == 0 && !resp.hasMore) {
                val updated = FolderCacheLogic.removeFolder(preferences.folderCache.value, normalized)
                preferences.setFolderCache(updated)
            }
            resp
        }
    }

    suspend fun clearCache() = syncMutex.withLock {
        preferences.clearFolderCache()
    }
}
