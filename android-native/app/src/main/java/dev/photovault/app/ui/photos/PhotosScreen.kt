package dev.photovault.app.ui.photos

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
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
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.CheckBox
import androidx.compose.material.icons.outlined.CheckBoxOutlineBlank
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Download
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Image
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.rounded.ChevronRight
import androidx.compose.material.icons.rounded.Home
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import coil3.compose.AsyncImage
import dev.photovault.app.AppContainer
import dev.photovault.app.core.model.PhotoView
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.ui.components.ConfirmDeleteDialog
import dev.photovault.app.ui.components.EmptyStateView
import dev.photovault.app.ui.components.ErrorBanner
import kotlinx.coroutines.launch

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun PhotosScreen(
    container: AppContainer,
) {
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    var searchQuery by remember { mutableStateOf("") }
    var browseByFolder by remember { mutableStateOf(true) }
    var currentFolder by remember { mutableStateOf("") }
    var cursorStack by remember { mutableStateOf<List<String?>>(listOf(null)) }
    var nextCursor by remember { mutableStateOf<String?>(null) }
    var hasMore by remember { mutableStateOf(false) }

    var photos by remember { mutableStateOf<List<PhotoView>>(emptyList()) }
    var folders by remember { mutableStateOf<List<String>>(emptyList()) }
    var loading by remember { mutableStateOf(false) }
    var errorMessage by remember { mutableStateOf<String?>(null) }

    val selectedIds = remember { mutableStateListOf<String>() }
    var deleteTargets by remember { mutableStateOf<List<PhotoView>?>(null) }
    var deleting by remember { mutableStateOf(false) }
    var downloadingId by remember { mutableStateOf<String?>(null) }
    var previewPhoto by remember { mutableStateOf<PhotoView?>(null) }
    var previewUrl by remember { mutableStateOf<String?>(null) }

    fun loadPage(cursor: String?, folder: String = currentFolder, query: String = searchQuery) {
        loading = true
        errorMessage = null
        scope.launch {
            container.photosRepository.listPhotos(
                limit = 50,
                cursor = cursor,
                folder = if (browseByFolder) folder.ifBlank { null } else null,
                delimiter = browseByFolder,
                query = query.ifBlank { null },
            ).onSuccess { resp ->
                photos = resp.photos
                folders = resp.folders.sorted()
                nextCursor = resp.nextContinuationToken
                hasMore = resp.hasMore
                selectedIds.clear()
            }.onFailure { err ->
                errorMessage = err.message ?: "Failed to load photos."
            }
            loading = false
        }
    }

    LaunchedEffect(browseByFolder, currentFolder) {
        cursorStack = listOf(null)
        loadPage(cursor = null)
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = {
                    Text(
                        if (selectedIds.isNotEmpty()) "${selectedIds.size} selected" else "Photos",
                        fontWeight = FontWeight.Bold,
                    )
                },
                actions = {
                    if (selectedIds.isNotEmpty()) {
                        IconButton(onClick = {
                            deleteTargets = photos.filter { it.photoId in selectedIds }
                        }) {
                            Icon(Icons.Outlined.Delete, contentDescription = "Delete selected", tint = MaterialTheme.colorScheme.error)
                        }
                        IconButton(onClick = { selectedIds.clear() }) {
                            Icon(Icons.Outlined.Close, contentDescription = "Clear selection")
                        }
                    } else {
                        IconButton(onClick = { browseByFolder = !browseByFolder }) {
                            Icon(
                                Icons.Outlined.Folder,
                                contentDescription = "Toggle folders",
                                tint = if (browseByFolder) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        IconButton(onClick = { loadPage(cursorStack.lastOrNull()) }, enabled = !loading) {
                            Icon(Icons.Outlined.Refresh, contentDescription = "Refresh")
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
            // Search input
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(
                    value = searchQuery,
                    onValueChange = { searchQuery = it },
                    placeholder = {
                        Text(
                            text = "Search name or folder…",
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    },
                    leadingIcon = { Icon(Icons.Outlined.Search, contentDescription = null) },
                    trailingIcon = {
                        if (searchQuery.isNotEmpty()) {
                            IconButton(onClick = {
                                searchQuery = ""
                                cursorStack = listOf(null)
                                loadPage(cursor = null, query = "")
                            }) {
                                Icon(Icons.Outlined.Close, contentDescription = "Clear search")
                            }
                        }
                    },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                    keyboardActions = KeyboardActions(
                        onSearch = {
                            cursorStack = listOf(null)
                            loadPage(cursor = null)
                        },
                    ),
                    shape = MaterialTheme.shapes.medium,
                    modifier = Modifier.weight(1f),
                )
                OutlinedButton(
                    onClick = {
                        cursorStack = listOf(null)
                        loadPage(cursor = null)
                    },
                    shape = MaterialTheme.shapes.medium,
                    contentPadding = PaddingValues(horizontal = 16.dp),
                    modifier = Modifier.height(56.dp),
                ) {
                    Text("Go", maxLines = 1)
                }
            }

            if (browseByFolder) {
                val crumbs = UploadPolicy.folderBreadcrumbs(currentFolder)
                if (crumbs.isNotEmpty() || folders.isNotEmpty()) {
                    Column(modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp)) {
                        if (crumbs.isNotEmpty()) {
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .horizontalScroll(rememberScrollState()),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                AssistChip(
                                    onClick = { currentFolder = "" },
                                    label = { Text("Root") },
                                    leadingIcon = { Icon(Icons.Rounded.Home, contentDescription = null, modifier = Modifier.size(16.dp)) },
                                )
                                crumbs.forEach { (name, path) ->
                                    Icon(
                                        Icons.Rounded.ChevronRight,
                                        contentDescription = null,
                                        modifier = Modifier.size(16.dp),
                                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                    AssistChip(
                                        onClick = { currentFolder = path },
                                        label = { Text(name) },
                                    )
                                }
                            }
                        }
                        if (folders.isNotEmpty()) {
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                folders.forEach { folder ->
                                    FilterChip(
                                        selected = false,
                                        onClick = { currentFolder = folder },
                                        leadingIcon = { Icon(Icons.Outlined.Folder, contentDescription = null, modifier = Modifier.size(16.dp)) },
                                        label = { Text(UploadPolicy.folderLeafName(folder)) },
                                    )
                                }
                            }
                        }
                    }
                }
            }

            if (!errorMessage.isNullOrBlank()) {
                ErrorBanner(
                    message = errorMessage!!,
                    onRetry = { loadPage(cursorStack.lastOrNull()) },
                    modifier = Modifier.padding(horizontal = 16.dp, vertical = 6.dp),
                )
            }

            when {
                loading -> {
                    Box(modifier = Modifier.weight(1f).fillMaxWidth(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                }

                photos.isEmpty() -> {
                    EmptyStateView(
                        icon = Icons.Outlined.PhotoLibrary,
                        title = if (searchQuery.isNotBlank()) "No matching photos" else "No photos in this folder",
                        subtitle = if (searchQuery.isNotBlank()) {
                            "Try clearing the search query or switching folders."
                        } else {
                            "Upload photos to see them stored safely in Cloudflare R2."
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
                        items(photos, key = { it.photoId }) { photo ->
                            val selected = photo.photoId in selectedIds
                            PhotoRowCard(
                                photo = photo,
                                selected = selected,
                                downloading = downloadingId == photo.photoId,
                                onToggleSelect = {
                                    if (selected) selectedIds.remove(photo.photoId) else selectedIds.add(photo.photoId)
                                },
                                onPreview = {
                                    previewPhoto = photo
                                    previewUrl = null
                                    scope.launch {
                                        runCatching { container.apiClient.getPhotoDownload(photo.photoId).downloadUrl }
                                            .onSuccess { previewUrl = it }
                                            .onFailure {
                                                previewPhoto = null
                                                snackbarHostState.showSnackbar("Could not load preview URL.")
                                            }
                                    }
                                },
                                onDownload = {
                                    downloadingId = photo.photoId
                                    scope.launch {
                                        container.photosRepository.downloadOriginalToDownloads(photo)
                                            .onSuccess { dest ->
                                                snackbarHostState.showSnackbar("Saved to $dest")
                                            }
                                            .onFailure { err ->
                                                snackbarHostState.showSnackbar(err.message ?: "Download failed.")
                                            }
                                        downloadingId = null
                                    }
                                },
                                onDelete = { deleteTargets = listOf(photo) },
                            )
                        }
                    }
                }
            }

            // Cursor pagination bar
            if (cursorStack.size > 1 || hasMore) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 16.dp, vertical = 8.dp),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    OutlinedButton(
                        onClick = {
                            if (cursorStack.size > 1) {
                                val nextStack = cursorStack.dropLast(1)
                                cursorStack = nextStack
                                loadPage(cursor = nextStack.lastOrNull())
                            }
                        },
                        enabled = cursorStack.size > 1 && !loading,
                    ) {
                        Text("Previous")
                    }
                    Text(
                        "Page ${cursorStack.size}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    OutlinedButton(
                        onClick = {
                            val token = nextCursor
                            if (hasMore && !token.isNullOrBlank()) {
                                cursorStack = cursorStack + token
                                loadPage(cursor = token)
                            }
                        },
                        enabled = hasMore && !nextCursor.isNullOrBlank() && !loading,
                    ) {
                        Text("Next")
                    }
                }
            }
        }
    }

    deleteTargets?.let { targets ->
        ConfirmDeleteDialog(
            title = if (targets.size == 1) "Delete photo?" else "Delete ${targets.size} photos?",
            message = "This permanently removes the selected original(s) from Cloudflare R2 and schedules an Immich library refresh.",
            confirmLabel = if (deleting) "Deleting…" else "Delete",
            onDismiss = { if (!deleting) deleteTargets = null },
            onConfirm = {
                if (deleting) return@ConfirmDeleteDialog
                deleting = true
                scope.launch {
                    var okCount = 0
                    var failCount = 0
                    for (t in targets) {
                        container.photosRepository.deletePhoto(t.photoId)
                            .onSuccess { okCount++ }
                            .onFailure { failCount++ }
                    }
                    deleting = false
                    deleteTargets = null
                    selectedIds.clear()
                    snackbarHostState.showSnackbar(
                        if (failCount == 0) "Deleted $okCount photo(s)." else "Deleted $okCount, failed $failCount.",
                    )
                    loadPage(cursorStack.lastOrNull())
                    container.storageRepository.refresh(forceRefresh = true)
                }
            },
        )
    }

    previewPhoto?.let { photo ->
        Dialog(
            onDismissRequest = { previewPhoto = null },
            properties = DialogProperties(usePlatformDefaultWidth = false),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .background(MaterialTheme.colorScheme.scrim.copy(alpha = 0.94f)),
            ) {
                val url = previewUrl
                if (url == null) {
                    CircularProgressIndicator(modifier = Modifier.align(Alignment.Center))
                } else {
                    AsyncImage(
                        model = url,
                        contentDescription = photo.filename,
                        contentScale = ContentScale.Fit,
                        modifier = Modifier.fillMaxSize(),
                    )
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(16.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = photo.filename,
                        color = androidx.compose.ui.graphics.Color.White,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    TextButton(onClick = { previewPhoto = null }) {
                        Text("Close", color = androidx.compose.ui.graphics.Color.White)
                    }
                }
            }
        }
    }
}

@Composable
private fun PhotoRowCard(
    photo: PhotoView,
    selected: Boolean,
    downloading: Boolean,
    onToggleSelect: () -> Unit,
    onPreview: () -> Unit,
    onDownload: () -> Unit,
    onDelete: () -> Unit,
) {
    Card(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onPreview),
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(
            containerColor = if (selected) {
                MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.45f)
            } else {
                MaterialTheme.colorScheme.surfaceContainerLow
            },
        ),
        border = BorderStroke(
            width = 1.dp,
            color = if (selected) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outlineVariant,
        ),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            IconButton(onClick = onToggleSelect) {
                Icon(
                    imageVector = if (selected) Icons.Outlined.CheckBox else Icons.Outlined.CheckBoxOutlineBlank,
                    contentDescription = "Select",
                    tint = if (selected) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Box(
                modifier = Modifier
                    .size(44.dp)
                    .clip(MaterialTheme.shapes.small)
                    .background(MaterialTheme.colorScheme.surfaceVariant),
                contentAlignment = Alignment.Center,
            ) {
                Icon(Icons.Outlined.Image, contentDescription = null, tint = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Spacer(Modifier.width(10.dp))
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = photo.filename,
                    style = MaterialTheme.typography.bodyMedium,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Spacer(Modifier.height(2.dp))
                Text(
                    text = "${UploadPolicy.formatBytes(photo.size)} • ${UploadPolicy.formatRelativeTime(photo.lastModified)}",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            IconButton(onClick = onDownload, enabled = !downloading) {
                if (downloading) {
                    CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                } else {
                    Icon(Icons.Outlined.Download, contentDescription = "Download original")
                }
            }
            IconButton(onClick = onDelete) {
                Icon(Icons.Outlined.Delete, contentDescription = "Delete", tint = MaterialTheme.colorScheme.error)
            }
        }
    }
}
