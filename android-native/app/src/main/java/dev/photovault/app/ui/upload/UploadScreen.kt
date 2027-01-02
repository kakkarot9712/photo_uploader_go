package dev.photovault.app.ui.upload

import android.Manifest
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.OpenableColumns
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ViewList
import androidx.compose.material.icons.outlined.AddPhotoAlternate
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.DeleteSweep
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.GridView
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Sync
import androidx.compose.material.icons.outlined.WarningAmber
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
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
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import coil3.compose.AsyncImage
import coil3.request.ImageRequest
import dev.photovault.app.AppContainer
import dev.photovault.app.core.db.UploadQueueEntity
import dev.photovault.app.core.db.UploadState
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.data.FolderCacheLogic
import dev.photovault.app.data.SelectedLocalPhoto
import java.time.Instant
import dev.photovault.app.ui.components.AlbumAssignSheet
import dev.photovault.app.ui.components.BadgeTone
import dev.photovault.app.ui.components.ConfirmDeleteDialog
import dev.photovault.app.ui.components.EmptyStateView
import dev.photovault.app.ui.components.FolderBrowserCard
import dev.photovault.app.ui.components.StatusBadge
import dev.photovault.app.ui.theme.PhotoVaultTheme
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun UploadScreen(
    container: AppContainer,
    onOpenGalleryPicker: () -> Unit,
    onOpenUploadProgress: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    val settings by container.preferences.settings.collectAsState()
    val folderCache by container.photosRepository.folderCache.collectAsState()
    val meta by container.metaRepository.meta.collectAsState()
    val queue by container.uploadRepository.queue.collectAsState(initial = emptyList())
    val workerRunning by container.uploadScheduler.isUploading.collectAsState(initial = false)

    var galleryView by remember { mutableStateOf(false) }
    var loadingFolders by remember { mutableStateOf(false) }
    var folderError by remember { mutableStateOf<String?>(null) }
    var editingItem by remember { mutableStateOf<UploadQueueEntity?>(null) }
    var showClearMenu by remember { mutableStateOf(false) }
    var showClearAllDialog by remember { mutableStateOf(false) }

    val defaultFolder = settings.defaultUploadFolder
    val subfolders = remember(folderCache.folders, defaultFolder) {
        FolderCacheLogic.directChildren(defaultFolder, folderCache.folders)
    }
    val syncStatusText = remember(folderCache.lastSyncedAtMs, folderCache.syncedParents, defaultFolder) {
        when {
            folderCache.lastSyncedAtMs > 0L -> {
                "Synced ${UploadPolicy.formatRelativeTime(Instant.ofEpochMilli(folderCache.lastSyncedAtMs).toString())}"
            }
            FolderCacheLogic.isParentSynced(folderCache, defaultFolder) -> "Cached locally"
            else -> "Not synced yet"
        }
    }

    fun syncFolders(parent: String = defaultFolder, forceRefresh: Boolean = false) {
        if (loadingFolders) return
        folderError = null
        scope.launch {
            container.preferences.ensureLoaded()
            val alreadyCached = FolderCacheLogic.isParentSynced(container.photosRepository.folderCache.value, parent)
            if (!forceRefresh && alreadyCached) {
                return@launch
            }
            loadingFolders = true
            container.photosRepository.syncFolders(parent, forceRefresh = forceRefresh)
                .onSuccess { synced ->
                    if (forceRefresh) {
                        snackbarHostState.showSnackbar("Synced ${synced.size} folder(s) from R2.")
                    }
                }
                .onFailure { err ->
                    folderError = err.message ?: "Unable to sync R2 folders."
                }
            loadingFolders = false
        }
    }

    LaunchedEffect(defaultFolder) {
        syncFolders(defaultFolder, forceRefresh = false)
    }

    val notificationPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission(),
    ) {
        container.uploadScheduler.startUploads()
    }

    fun startUploadWork() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            container.uploadScheduler.startUploads()
        }
    }

    val systemPickerLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.GetMultipleContents(),
    ) { uris ->
        if (uris.isEmpty()) return@rememberLauncherForActivityResult
        scope.launch {
            val selected = withContext(Dispatchers.IO) {
                uris.mapNotNull { readSelectedPhotoMeta(context.contentResolver, it) }
            }
            container.preferences.ensureLoaded()
            val liveDefaultFolder = container.preferences.settings.value.defaultUploadFolder
            val liveMeta = container.metaRepository.meta.value
            val added = container.uploadRepository.enqueueSelected(selected, liveDefaultFolder, liveMeta)
            snackbarHostState.showSnackbar("Added $added photo(s) to queue.")
        }
    }

    val queuedCount = remember(queue) { queue.count { it.state == UploadState.QUEUED } }
    val queuedMismatchCount = remember(queue, defaultFolder) {
        queue.count { it.state == UploadState.QUEUED && !it.hasCustomFolder && it.folder != defaultFolder }
    }
    val activeCount = remember(queue) { queue.count { it.state in UploadState.ACTIVE } }
    val completedCount = remember(queue) { queue.count { it.state == UploadState.COMPLETED } }
    val failedCount = remember(queue) { queue.count { it.state in UploadState.RETRYABLE } }

    val folderSuggestions = remember(folderCache.folders, queue, defaultFolder) {
        (listOf(defaultFolder) + folderCache.folders + queue.map { it.folder })
            .map { it.trimEnd('/') }
            .filter { it.isNotBlank() }
            .distinct()
            .sorted()
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = { Text("Upload", fontWeight = FontWeight.Bold) },
                actions = {
                    if (queue.isNotEmpty()) {
                        IconButton(onClick = onOpenUploadProgress) {
                            Icon(
                                imageVector = Icons.Outlined.Sync,
                                contentDescription = "Upload progress",
                                tint = if (activeCount > 0 || workerRunning) {
                                    MaterialTheme.colorScheme.primary
                                } else {
                                    MaterialTheme.colorScheme.onSurfaceVariant
                                },
                            )
                        }
                    }
                    IconButton(onClick = { galleryView = !galleryView }) {
                        Icon(
                            imageVector = if (galleryView) Icons.AutoMirrored.Outlined.ViewList else Icons.Outlined.GridView,
                            contentDescription = if (galleryView) "List view" else "Gallery view",
                        )
                    }
                    if (queue.isNotEmpty()) {
                        Box {
                            IconButton(onClick = { showClearMenu = true }) {
                                Icon(Icons.Outlined.DeleteSweep, contentDescription = "Clear queue options")
                            }
                            DropdownMenu(
                                expanded = showClearMenu,
                                onDismissRequest = { showClearMenu = false },
                            ) {
                                if (completedCount > 0 || failedCount > 0) {
                                    DropdownMenuItem(
                                        text = { Text("Clear finished") },
                                        onClick = {
                                            showClearMenu = false
                                            scope.launch { container.uploadRepository.clearFinished() }
                                        },
                                    )
                                }
                                DropdownMenuItem(
                                    text = {
                                        Text(
                                            text = "Clear all",
                                            color = MaterialTheme.colorScheme.error,
                                        )
                                    },
                                    onClick = {
                                        showClearMenu = false
                                        showClearAllDialog = true
                                    },
                                )
                            }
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
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                FolderBrowserCard(
                    currentFolder = defaultFolder,
                    subfolders = subfolders,
                    loading = loadingFolders,
                    error = folderError,
                    syncStatusText = syncStatusText,
                    onSelectFolder = { folder ->
                        scope.launch {
                            container.uploadRepository.setDefaultFolder(folder)
                        }
                    },
                    onCreateFolder = { normalized ->
                        scope.launch {
                            container.photosRepository.addLocalFolder(normalized)
                            container.uploadRepository.setDefaultFolder(normalized)
                            snackbarHostState.showSnackbar("Destination set to ${normalized.trimEnd('/')}")
                        }
                    },
                    onRefresh = { syncFolders(defaultFolder, forceRefresh = true) },
                    queuedMismatchCount = queuedMismatchCount,
                    onApplyToQueued = {
                        scope.launch {
                            container.uploadRepository.applyFolderToQueued(defaultFolder)
                                .onSuccess { updated ->
                                    if (updated > 0) {
                                        snackbarHostState.showSnackbar(
                                            "Updated $updated queued photo(s) to ${UploadPolicy.folderDisplayLabel(defaultFolder)}.",
                                        )
                                    }
                                }
                        }
                    },
                )

                // Picker buttons
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Button(
                        onClick = onOpenGalleryPicker,
                        modifier = Modifier.weight(1f),
                        shape = MaterialTheme.shapes.medium,
                    ) {
                        Icon(Icons.Outlined.PhotoLibrary, contentDescription = null, modifier = Modifier.size(18.dp))
                        Spacer(Modifier.width(6.dp))
                        Text("Gallery picker", maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                    OutlinedButton(
                        onClick = { systemPickerLauncher.launch("image/*") },
                        shape = MaterialTheme.shapes.medium,
                    ) {
                        Icon(Icons.Outlined.AddPhotoAlternate, contentDescription = null, modifier = Modifier.size(18.dp))
                        Spacer(Modifier.width(6.dp))
                        Text("System")
                    }
                }

                // Queue actions bar
                if (queue.isNotEmpty()) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "${queue.size} total • $completedCount verified" +
                                (if (failedCount > 0) " • $failedCount failed" else ""),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier
                                .weight(1f)
                                .clickable(onClick = onOpenUploadProgress),
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                            if (failedCount > 0 && activeCount == 0) {
                                TextButton(onClick = {
                                    scope.launch {
                                        container.uploadRepository.retryAllFailed()
                                        startUploadWork()
                                        onOpenUploadProgress()
                                    }
                                }) {
                                    Text("Retry failed")
                                }
                            }
                            if (workerRunning || activeCount > 0) {
                                OutlinedButton(
                                    onClick = onOpenUploadProgress,
                                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp),
                                ) {
                                    Text("Progress")
                                }
                            } else if (queuedCount > 0) {
                                Button(
                                    onClick = {
                                        startUploadWork()
                                        onOpenUploadProgress()
                                    },
                                    contentPadding = PaddingValues(horizontal = 14.dp, vertical = 4.dp),
                                ) {
                                    Icon(Icons.Outlined.CloudUpload, contentDescription = null, modifier = Modifier.size(16.dp))
                                    Spacer(Modifier.width(6.dp))
                                    Text("Upload ($queuedCount)")
                                }
                            }
                        }
                    }
                }
            }

            Spacer(Modifier.height(8.dp))

            if (queue.isEmpty()) {
                EmptyStateView(
                    icon = Icons.Outlined.CloudUpload,
                    title = "Queue is empty",
                    subtitle = if (meta?.localStagingEnabled == true) {
                        "Pick original photos from your gallery to upload & verify in R2, then publish to local Immich storage."
                    } else {
                        "Pick original photos from your gallery to stream directly to Cloudflare R2 in the background."
                    },
                    actionLabel = "Open gallery picker",
                    onAction = onOpenGalleryPicker,
                    modifier = Modifier.weight(1f),
                )
            } else if (galleryView) {
                LazyVerticalGrid(
                    columns = GridCells.Fixed(2),
                    modifier = Modifier.weight(1f),
                    contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    items(queue, key = { it.id }) { item ->
                        UploadQueueGridCard(
                            item = item,
                            onEditFolder = { editingItem = item },
                            onRetry = {
                                scope.launch {
                                    container.uploadRepository.retryItem(item.id)
                                    startUploadWork()
                                }
                            },
                            onRemove = { scope.launch { container.uploadRepository.removeItem(item.id) } },
                        )
                    }
                }
            } else {
                LazyColumn(
                    modifier = Modifier.weight(1f),
                    contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    items(queue, key = { it.id }) { item ->
                        UploadQueueListCard(
                            item = item,
                            onEditFolder = { editingItem = item },
                            onRetry = {
                                scope.launch {
                                    container.uploadRepository.retryItem(item.id)
                                    startUploadWork()
                                }
                            },
                            onCancel = { scope.launch { container.uploadRepository.cancelItem(item.id) } },
                            onRemove = { scope.launch { container.uploadRepository.removeItem(item.id) } },
                        )
                    }
                }
            }
        }
    }

    editingItem?.let { item ->
        AlbumAssignSheet(
            filename = item.filename,
            currentFolder = item.folder,
            hasCustomFolder = item.hasCustomFolder,
            defaultFolder = defaultFolder,
            suggestions = folderSuggestions,
            onDismiss = { editingItem = null },
            onApply = { folder ->
                scope.launch {
                    if (folder.isNotBlank()) {
                        container.photosRepository.addLocalFolder(folder)
                    }
                    container.uploadRepository.setItemFolder(item.id, folder)
                }
            },
            onResetToDefault = {
                scope.launch {
                    container.uploadRepository.setItemFolder(item.id, null)
                }
            },
        )
    }

    if (showClearAllDialog) {
        val isActive = activeCount > 0 || workerRunning
        ConfirmDeleteDialog(
            title = "Clear upload queue?",
            message = if (isActive) {
                "This cancels active uploads and removes all ${queue.size} item(s) from the queue. Photos already verified in R2 will not be deleted."
            } else {
                "This removes all ${queue.size} item(s) from the upload queue. Photos already verified in R2 will not be deleted."
            },
            confirmLabel = "Clear all",
            onDismiss = { showClearAllDialog = false },
            onConfirm = {
                showClearAllDialog = false
                scope.launch {
                    if (isActive) {
                        container.uploadScheduler.cancelAll()
                    }
                    container.uploadRepository.clearAll()
                    snackbarHostState.showSnackbar("Cleared upload queue.")
                }
            },
        )
    }
}

@Composable
private fun UploadQueueListCard(
    item: UploadQueueEntity,
    onEditFolder: () -> Unit,
    onRetry: () -> Unit,
    onCancel: () -> Unit,
    onRemove: () -> Unit,
) {
    val context = LocalContext.current
    val editable = item.state == UploadState.QUEUED || item.state in UploadState.RETRYABLE
    val (badgeLabel, badgeTone) = statusBadgeFor(item.state)

    Card(
        modifier = Modifier.fillMaxWidth(),
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
    ) {
        Column(modifier = Modifier.padding(12.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Box(
                    modifier = Modifier
                        .size(56.dp)
                        .clip(MaterialTheme.shapes.small)
                        .background(MaterialTheme.colorScheme.surfaceVariant),
                    contentAlignment = Alignment.Center,
                ) {
                    AsyncImage(
                        model = ImageRequest.Builder(context)
                            .data(Uri.parse(item.contentUri))
                            .size(160)
                            .build(),
                        contentDescription = item.filename,
                        contentScale = ContentScale.Crop,
                        modifier = Modifier.fillMaxSize(),
                    )
                    if (item.mimeType.startsWith("video/", ignoreCase = true)) {
                        Box(
                            modifier = Modifier
                                .size(24.dp)
                                .clip(RoundedCornerShape(999.dp))
                                .background(Color.Black.copy(alpha = 0.6f)),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.PlayArrow,
                                contentDescription = "Video",
                                tint = Color.White,
                                modifier = Modifier.size(16.dp),
                            )
                        }
                    }
                }
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = item.filename,
                        style = MaterialTheme.typography.bodyMedium,
                        fontWeight = FontWeight.SemiBold,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Spacer(Modifier.height(2.dp))
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = UploadPolicy.formatBytes(item.size),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f, fill = false),
                        )
                        StatusBadge(label = badgeLabel, tone = badgeTone)
                    }
                }
                if (item.state == UploadState.UPLOADING) {
                    IconButton(onClick = onCancel) {
                        Icon(Icons.Outlined.Close, contentDescription = "Cancel")
                    }
                } else if (item.state in UploadState.RETRYABLE) {
                    IconButton(onClick = onRetry) {
                        Icon(Icons.Outlined.Refresh, contentDescription = "Retry")
                    }
                    IconButton(onClick = onRemove) {
                        Icon(Icons.Outlined.Close, contentDescription = "Remove")
                    }
                } else if (item.state == UploadState.QUEUED || item.state == UploadState.COMPLETED) {
                    IconButton(onClick = onRemove) {
                        Icon(Icons.Outlined.Close, contentDescription = "Remove")
                    }
                }
            }

            Spacer(Modifier.height(8.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                AssistChip(
                    onClick = { if (editable) onEditFolder() },
                    enabled = editable,
                    leadingIcon = { Icon(Icons.Outlined.Folder, contentDescription = null, modifier = Modifier.size(16.dp)) },
                    label = {
                        Text(
                            text = UploadPolicy.folderDisplayLabel(item.folder) +
                                (if (item.hasCustomFolder) " • custom" else ""),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            style = MaterialTheme.typography.labelSmall,
                        )
                    },
                )
                if (item.state == UploadState.UPLOADING) {
                    Text(
                        text = "${(item.progressFraction * 100).toInt()}%",
                        style = MaterialTheme.typography.labelMedium,
                        fontWeight = FontWeight.SemiBold,
                        color = MaterialTheme.colorScheme.primary,
                    )
                }
            }

            if (item.state in UploadState.ACTIVE) {
                Spacer(Modifier.height(6.dp))
                if (item.state == UploadState.UPLOADING) {
                    LinearProgressIndicator(
                        progress = { item.progressFraction },
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(6.dp)
                            .clip(RoundedCornerShape(999.dp)),
                    )
                } else {
                    LinearProgressIndicator(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(6.dp)
                            .clip(RoundedCornerShape(999.dp)),
                    )
                }
            }

            if (!item.error.isNullOrBlank()) {
                Spacer(Modifier.height(6.dp))
                Text(
                    text = item.error,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }
            if (!item.gallerySyncError.isNullOrBlank() && item.state == UploadState.COMPLETED) {
                Spacer(Modifier.height(6.dp))
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Icon(
                        Icons.Outlined.WarningAmber,
                        contentDescription = null,
                        tint = PhotoVaultTheme.extendedColors.warning,
                        modifier = Modifier.size(14.dp),
                    )
                    Text(
                        text = "Saved to R2. Gallery sync pending: ${item.gallerySyncError}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
}

@Composable
private fun UploadQueueGridCard(
    item: UploadQueueEntity,
    onEditFolder: () -> Unit,
    onRetry: () -> Unit,
    onRemove: () -> Unit,
) {
    val context = LocalContext.current
    val editable = item.state == UploadState.QUEUED || item.state in UploadState.RETRYABLE
    val (badgeLabel, badgeTone) = statusBadgeFor(item.state)

    Card(
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
    ) {
        Column {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(1f)
                    .background(MaterialTheme.colorScheme.surfaceVariant),
            ) {
                AsyncImage(
                    model = ImageRequest.Builder(context)
                        .data(Uri.parse(item.contentUri))
                        .size(320)
                        .build(),
                    contentDescription = item.filename,
                    contentScale = ContentScale.Crop,
                    modifier = Modifier.fillMaxSize(),
                )
                if (item.mimeType.startsWith("video/", ignoreCase = true)) {
                    Box(
                        modifier = Modifier
                            .align(Alignment.Center)
                            .size(36.dp)
                            .clip(RoundedCornerShape(999.dp))
                            .background(Color.Black.copy(alpha = 0.6f)),
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.PlayArrow,
                            contentDescription = "Video",
                            tint = Color.White,
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
                StatusBadge(
                    label = badgeLabel,
                    tone = badgeTone,
                    modifier = Modifier
                        .align(Alignment.TopStart)
                        .padding(6.dp),
                )
                if (item.state != UploadState.UPLOADING) {
                    Surface(
                        color = MaterialTheme.colorScheme.surface.copy(alpha = 0.85f),
                        shape = RoundedCornerShape(999.dp),
                        modifier = Modifier
                            .align(Alignment.TopEnd)
                            .padding(6.dp)
                            .clickable(onClick = onRemove),
                    ) {
                        Icon(
                            Icons.Outlined.Close,
                            contentDescription = "Remove",
                            modifier = Modifier
                                .padding(4.dp)
                                .size(16.dp),
                        )
                    }
                }
                if (item.state == UploadState.UPLOADING) {
                    LinearProgressIndicator(
                        progress = { item.progressFraction },
                        modifier = Modifier
                            .align(Alignment.BottomCenter)
                            .fillMaxWidth()
                            .height(5.dp),
                    )
                }
            }
            Column(modifier = Modifier.padding(8.dp)) {
                Text(
                    text = item.filename,
                    style = MaterialTheme.typography.bodySmall,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Spacer(Modifier.height(4.dp))
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable(enabled = editable, onClick = onEditFolder),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Icon(Icons.Outlined.Folder, contentDescription = null, modifier = Modifier.size(14.dp), tint = MaterialTheme.colorScheme.primary)
                    Text(
                        text = UploadPolicy.folderLeafName(item.folder),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.primary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    if (item.state in UploadState.RETRYABLE) {
                        Icon(
                            Icons.Outlined.Refresh,
                            contentDescription = "Retry",
                            modifier = Modifier
                                .size(16.dp)
                                .clickable(onClick = onRetry),
                        )
                    }
                }
            }
        }
    }
}

private fun statusBadgeFor(state: String): Pair<String, BadgeTone> = when (state) {
    UploadState.COMPLETED -> "Verified" to BadgeTone.SUCCESS
    UploadState.UPLOADING -> "Uploading" to BadgeTone.INFO
    UploadState.PREPARING -> "Preparing" to BadgeTone.INFO
    UploadState.VERIFYING -> "Verifying" to BadgeTone.INFO
    UploadState.FAILED -> "Failed" to BadgeTone.ERROR
    UploadState.CANCELLED -> "Cancelled" to BadgeTone.WARNING
    else -> "Queued" to BadgeTone.NEUTRAL
}

private fun readSelectedPhotoMeta(
    resolver: android.content.ContentResolver,
    uri: Uri,
): SelectedLocalPhoto? {
    var name = "photo_${System.currentTimeMillis()}.jpg"
    var size = 0L
    resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
        if (c.moveToFirst()) {
            val nIdx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
            val sIdx = c.getColumnIndex(OpenableColumns.SIZE)
            if (nIdx >= 0 && !c.isNull(nIdx)) name = c.getString(nIdx)
            if (sIdx >= 0 && !c.isNull(sIdx)) size = c.getLong(sIdx)
        }
    }
    val mime = resolver.getType(uri).orEmpty()
    return SelectedLocalPhoto(
        contentUri = uri.toString(),
        filename = name,
        mimeType = mime,
        size = size,
    )
}
