package dev.photovault.app.ui.photos

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.CreateNewFolder
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.rounded.ChevronRight
import androidx.compose.material.icons.rounded.Home
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.photovault.app.AppContainer
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.data.FolderCacheLogic
import dev.photovault.app.ui.components.BadgeTone
import dev.photovault.app.ui.components.ConfirmDeleteDialog
import dev.photovault.app.ui.components.EmptyStateView
import dev.photovault.app.ui.components.ErrorBanner
import dev.photovault.app.ui.components.StatusBadge
import kotlinx.coroutines.launch
import java.time.Instant

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PhotosScreen(
    container: AppContainer,
) {
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    val folderCache by container.photosRepository.folderCache.collectAsState()

    var currentFolder by remember { mutableStateOf("") }
    var filterQuery by remember { mutableStateOf("") }
    var loading by remember { mutableStateOf(false) }
    var errorMessage by remember { mutableStateOf<String?>(null) }

    var showNewFolder by remember { mutableStateOf(false) }
    var newFolderName by remember { mutableStateOf("") }
    var newFolderError by remember { mutableStateOf<String?>(null) }
    var pendingDeleteFolder by remember { mutableStateOf<String?>(null) }
    var deletingFolder by remember { mutableStateOf(false) }

    val allDirectFolders = remember(folderCache.folders, currentFolder) {
        FolderCacheLogic.directChildren(currentFolder, folderCache.folders)
    }

    val visibleFolders = remember(allDirectFolders, filterQuery) {
        val q = filterQuery.trim().lowercase()
        if (q.isEmpty()) {
            allDirectFolders
        } else {
            allDirectFolders.filter { folder ->
                UploadPolicy.folderLeafName(folder).lowercase().contains(q) ||
                    folder.lowercase().contains(q)
            }
        }
    }

    val syncStatusText = remember(folderCache.lastSyncedAtMs, folderCache.syncedParents, currentFolder) {
        when {
            folderCache.lastSyncedAtMs > 0L -> {
                "Cached locally • Synced ${UploadPolicy.formatRelativeTime(Instant.ofEpochMilli(folderCache.lastSyncedAtMs).toString())}"
            }
            FolderCacheLogic.isParentSynced(folderCache, currentFolder) -> "Cached locally"
            else -> "Not synced yet"
        }
    }

    fun syncFolders(folder: String = currentFolder, forceRefresh: Boolean = false) {
        if (loading) return
        errorMessage = null
        scope.launch {
            container.preferences.ensureLoaded()
            val alreadyCached = FolderCacheLogic.isParentSynced(container.photosRepository.folderCache.value, folder)
            if (!forceRefresh && alreadyCached) {
                return@launch
            }
            loading = true
            container.photosRepository.syncFolders(folder, forceRefresh = forceRefresh)
                .onSuccess { synced ->
                    if (forceRefresh) {
                        snackbarHostState.showSnackbar("Synced ${synced.size} folder(s) from R2.")
                    }
                }
                .onFailure { err ->
                    errorMessage = err.message ?: "Failed to sync folders."
                }
            loading = false
        }
    }

    LaunchedEffect(currentFolder) {
        syncFolders(currentFolder, forceRefresh = false)
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = {
                    Column {
                        Text("Folders", fontWeight = FontWeight.Bold)
                        Text(
                            text = syncStatusText,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                },
                actions = {
                    if (currentFolder.isNotEmpty()) {
                        IconButton(
                            onClick = { pendingDeleteFolder = currentFolder },
                            enabled = !deletingFolder,
                        ) {
                            Icon(
                                Icons.Outlined.Delete,
                                contentDescription = "Delete current folder",
                                tint = MaterialTheme.colorScheme.error,
                            )
                        }
                    }
                    IconButton(onClick = {
                        showNewFolder = !showNewFolder
                        newFolderError = null
                    }) {
                        Icon(Icons.Outlined.CreateNewFolder, contentDescription = "New folder")
                    }
                    IconButton(onClick = { syncFolders(currentFolder, forceRefresh = true) }, enabled = !loading) {
                        if (loading) {
                            CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                        } else {
                            Icon(Icons.Outlined.Refresh, contentDescription = "Sync folders from R2")
                        }
                    }
                },
                scrollBehavior = scrollBehavior,
            )
        },
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
        ) {
            // Local filter input (never hits R2)
            OutlinedTextField(
                value = filterQuery,
                onValueChange = { filterQuery = it },
                placeholder = {
                    Text(
                        text = "Filter cached folders…",
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                },
                leadingIcon = { Icon(Icons.Outlined.Search, contentDescription = null) },
                trailingIcon = {
                    if (filterQuery.isNotEmpty()) {
                        IconButton(onClick = { filterQuery = "" }) {
                            Icon(Icons.Outlined.Close, contentDescription = "Clear filter")
                        }
                    }
                },
                singleLine = true,
                shape = MaterialTheme.shapes.medium,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 8.dp),
            )

            // Optional inline folder creator
            if (showNewFolder) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 16.dp, vertical = 4.dp),
                    verticalAlignment = Alignment.Top,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    OutlinedTextField(
                        value = newFolderName,
                        onValueChange = {
                            newFolderName = it
                            newFolderError = null
                        },
                        label = { Text("New folder name", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        placeholder = { Text("e.g. trips/goa", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        singleLine = true,
                        shape = MaterialTheme.shapes.medium,
                        isError = newFolderError != null,
                        supportingText = newFolderError?.let { msg -> { Text(msg) } },
                        modifier = Modifier.weight(1f),
                    )
                    Button(
                        onClick = {
                            val candidate = if (currentFolder.isNotBlank() && !newFolderName.trim().contains('/')) {
                                currentFolder + newFolderName.trim()
                            } else {
                                newFolderName.trim()
                            }
                            UploadPolicy.normalizeFolderPrefix(candidate)
                                .onSuccess { normalized ->
                                    if (normalized.isEmpty()) {
                                        newFolderError = "Enter a folder name."
                                    } else {
                                        scope.launch {
                                            container.photosRepository.addLocalFolder(normalized)
                                            snackbarHostState.showSnackbar("Created folder ${normalized.trimEnd('/')} (cached).")
                                        }
                                        newFolderName = ""
                                        showNewFolder = false
                                    }
                                }
                                .onFailure { err ->
                                    newFolderError = err.message ?: "Invalid folder path."
                                }
                        },
                        shape = MaterialTheme.shapes.medium,
                        modifier = Modifier
                            .padding(top = 8.dp)
                            .height(56.dp),
                    ) {
                        Text("Create", maxLines = 1)
                    }
                }
            }

            // Breadcrumbs
            val crumbs = UploadPolicy.folderBreadcrumbs(currentFolder)
            if (crumbs.isNotEmpty()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .horizontalScroll(rememberScrollState())
                        .padding(horizontal = 16.dp, vertical = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    AssistChip(
                        onClick = {
                            currentFolder = ""
                            filterQuery = ""
                        },
                        label = { Text("Root") },
                        leadingIcon = {
                            Icon(Icons.Rounded.Home, contentDescription = null, modifier = Modifier.size(16.dp))
                        },
                    )
                    crumbs.forEach { (name, path) ->
                        Icon(
                            Icons.Rounded.ChevronRight,
                            contentDescription = null,
                            modifier = Modifier.size(16.dp),
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        AssistChip(
                            onClick = {
                                currentFolder = path
                                filterQuery = ""
                            },
                            label = { Text(name) },
                        )
                    }
                }
            }

            Text(
                text = "Folder-only mode saves R2 reads. Browse photos and videos in Immich.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp),
            )

            if (deletingFolder) {
                LinearProgressIndicator(modifier = Modifier.fillMaxWidth())
            }

            if (!errorMessage.isNullOrBlank()) {
                ErrorBanner(
                    message = errorMessage!!,
                    onRetry = { syncFolders(currentFolder, forceRefresh = true) },
                    modifier = Modifier.padding(horizontal = 16.dp, vertical = 6.dp),
                )
            }

            when {
                loading && visibleFolders.isEmpty() -> {
                    Box(
                        modifier = Modifier
                            .weight(1f)
                            .fillMaxWidth(),
                        contentAlignment = Alignment.Center,
                    ) {
                        CircularProgressIndicator()
                    }
                }

                visibleFolders.isEmpty() -> {
                    EmptyStateView(
                        icon = Icons.Outlined.Folder,
                        title = if (filterQuery.isNotBlank()) "No matching folders" else "No subfolders",
                        subtitle = if (filterQuery.isNotBlank()) {
                            "Try clearing the filter or tap refresh to sync from R2."
                        } else {
                            "Folders are cached on this device. Tap refresh to sync from R2, or browse assets in Immich."
                        },
                        actionLabel = if (filterQuery.isNotBlank()) "Clear filter" else "Sync from R2",
                        onAction = {
                            if (filterQuery.isNotBlank()) {
                                filterQuery = ""
                            } else {
                                syncFolders(currentFolder, forceRefresh = true)
                            }
                        },
                        modifier = Modifier.weight(1f),
                    )
                }

                else -> {
                    LazyColumn(
                        modifier = Modifier.weight(1f),
                        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        items(visibleFolders, key = { it }) { folder ->
                            val isLocalOnly = folder in folderCache.localCreatedFolders
                            FolderRowCard(
                                folder = folder,
                                isLocalOnly = isLocalOnly,
                                onClick = {
                                    currentFolder = folder
                                    filterQuery = ""
                                },
                                onDeleteClick = { pendingDeleteFolder = folder },
                            )
                        }
                    }
                }
            }
        }
    }

    pendingDeleteFolder?.let { target ->
        val isLocalOnly = target in folderCache.localCreatedFolders
        ConfirmDeleteDialog(
            title = "Delete folder \"${UploadPolicy.folderLeafName(target)}\"?",
            message = if (isLocalOnly) {
                "Remove this local-only folder from your device cache?"
            } else {
                "This permanently deletes all photos and subfolders inside \"${target.trimEnd('/')}\" from Cloudflare R2 and schedules an Immich gallery refresh."
            },
            confirmLabel = if (isLocalOnly) "Remove" else "Delete permanently",
            onDismiss = {
                if (!deletingFolder) pendingDeleteFolder = null
            },
            onConfirm = {
                if (deletingFolder) return@ConfirmDeleteDialog
                pendingDeleteFolder = null
                deletingFolder = true
                scope.launch {
                    container.photosRepository.deleteFolder(target, isLocalOnly = isLocalOnly)
                        .onSuccess { res ->
                            val msg = when {
                                isLocalOnly -> "Removed local folder ${UploadPolicy.folderLeafName(target)}."
                                res.failedCount > 0 -> "Deleted ${res.deletedCount} file(s); ${res.failedCount} failed."
                                res.hasMore -> "Deleted ${res.deletedCount} file(s). Delete again to remove remaining files."
                                else -> "Deleted ${UploadPolicy.folderLeafName(target)} (${res.deletedCount} file(s))."
                            }
                            if (currentFolder == target && res.failedCount == 0 && !res.hasMore) {
                                val parts = target.trimEnd('/').split('/').filter { it.isNotEmpty() }
                                currentFolder = if (parts.size > 1) parts.dropLast(1).joinToString("/") + "/" else ""
                            }
                            deletingFolder = false
                            if (!isLocalOnly) {
                                launch { container.storageRepository.refresh(forceRefresh = true) }
                                launch { container.gallerySyncRepository.refresh() }
                            }
                            snackbarHostState.showSnackbar(msg)
                        }
                        .onFailure { err ->
                            deletingFolder = false
                            errorMessage = err.message ?: "Failed to delete folder."
                            snackbarHostState.showSnackbar(err.message ?: "Failed to delete folder.")
                        }
                }
            },
        )
    }
}

@Composable
private fun FolderRowCard(
    folder: String,
    isLocalOnly: Boolean,
    onClick: () -> Unit,
    onDeleteClick: () -> Unit,
) {
    Card(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick),
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surfaceContainerLow,
        ),
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 14.dp, vertical = 14.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.Outlined.Folder,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
                modifier = Modifier.size(22.dp),
            )
            Spacer(Modifier.width(12.dp))
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = UploadPolicy.folderLeafName(folder),
                    style = MaterialTheme.typography.bodyMedium,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = folder.trimEnd('/'),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (isLocalOnly) {
                StatusBadge(label = "Local", tone = BadgeTone.INFO)
                Spacer(Modifier.width(4.dp))
            }
            IconButton(onClick = onDeleteClick) {
                Icon(
                    imageVector = Icons.Outlined.Delete,
                    contentDescription = "Delete folder ${UploadPolicy.folderLeafName(folder)}",
                    tint = MaterialTheme.colorScheme.error,
                    modifier = Modifier.size(20.dp),
                )
            }
            Icon(
                imageVector = Icons.Rounded.ChevronRight,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}
