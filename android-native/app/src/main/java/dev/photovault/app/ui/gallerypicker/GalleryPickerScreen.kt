package dev.photovault.app.ui.gallerypicker

import android.content.Intent
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTransformGestures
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
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.lazy.grid.rememberLazyGridState
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.outlined.Collections
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.OpenInFull
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.SelectAll
import androidx.compose.material.icons.rounded.Videocam
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExposedDropdownMenuBox
import androidx.compose.material3.ExposedDropdownMenuDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.MenuAnchorType
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil3.compose.AsyncImage
import coil3.request.ImageRequest
import coil3.request.crossfade
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.data.SelectedLocalPhoto
import dev.photovault.app.media.DeviceAlbum
import dev.photovault.app.media.DeviceMediaRepository
import dev.photovault.app.media.DevicePhoto
import dev.photovault.app.media.MediaAccessLevel
import dev.photovault.app.media.MediaPermissions
import dev.photovault.app.ui.components.EmptyStateView
import dev.photovault.app.ui.theme.PhotoVaultTheme
import kotlinx.coroutines.launch

/**
 * Returns the IDs of unselected assets located strictly between the first and last
 * already-selected asset in [orderedIds], preserving the order of [orderedIds].
 */
fun findUnselectedBetweenIds(
    orderedIds: List<Long>,
    selectedIds: Set<Long>,
): List<Long> {
    if (orderedIds.size < 3 || selectedIds.size < 2) return emptyList()
    var firstIdx = -1
    var lastIdx = -1
    for (i in orderedIds.indices) {
        if (orderedIds[i] in selectedIds) {
            if (firstIdx == -1) firstIdx = i
            lastIdx = i
        }
    }
    if (firstIdx == -1 || lastIdx - firstIdx <= 1) return emptyList()
    val result = ArrayList<Long>()
    for (i in (firstIdx + 1) until lastIdx) {
        val id = orderedIds[i]
        if (id !in selectedIds) {
            result.add(id)
        }
    }
    return result
}

fun formatVideoDuration(durationMs: Long): String {
    if (durationMs <= 0L) return "0:00"
    val totalSeconds = durationMs / 1000L
    val hours = totalSeconds / 3600L
    val minutes = (totalSeconds % 3600L) / 60L
    val seconds = totalSeconds % 60L
    return if (hours > 0L) {
        "%d:%02d:%02d".format(hours, minutes, seconds)
    } else {
        "%d:%02d".format(minutes, seconds)
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun GalleryPickerScreen(
    mediaRepository: DeviceMediaRepository,
    initialAlbumId: String = DeviceMediaRepository.ALL_ALBUMS_ID,
    onAlbumSelected: (String) -> Unit = {},
    onBack: () -> Unit,
    onConfirmSelection: (List<SelectedLocalPhoto>) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var accessLevel by remember { mutableStateOf(MediaPermissions.accessLevel(context)) }
    var hasVideoAccess by remember { mutableStateOf(MediaPermissions.hasVideoAccess(context)) }
    var albums by remember { mutableStateOf<List<DeviceAlbum>>(emptyList()) }
    var selectedAlbumId by remember(initialAlbumId) {
        mutableStateOf(initialAlbumId.ifBlank { DeviceMediaRepository.ALL_ALBUMS_ID })
    }

    val photos = remember { mutableStateListOf<DevicePhoto>() }
    val selectedOrder = remember { mutableStateListOf<Long>() }
    val photoById = remember { HashMap<Long, DevicePhoto>() }

    var loading by remember { mutableStateOf(false) }
    var loadingMore by remember { mutableStateOf(false) }
    var selectingAll by remember { mutableStateOf(false) }
    var hasMore by remember { mutableStateOf(false) }
    var nextOffset by remember { mutableIntStateOf(0) }
    var lightboxIndex by remember { mutableStateOf<Int?>(null) }

    val gridState = rememberLazyGridState()

    val allSelectedInCurrentAlbum by remember {
        derivedStateOf {
            val albumCount = albums.firstOrNull { it.id == selectedAlbumId }?.count ?: 0
            if (albumCount <= 0) {
                false
            } else if (selectedAlbumId == DeviceMediaRepository.ALL_ALBUMS_ID) {
                selectedOrder.size >= albumCount
            } else {
                selectedOrder.count { photoById[it]?.bucketId == selectedAlbumId } >= albumCount
            }
        }
    }

    val unselectedBetweenIds by remember {
        derivedStateOf {
            val selectedSet = selectedOrder.toHashSet()
            findUnselectedBetweenIds(photos.map { it.id }, selectedSet)
        }
    }

    fun selectBetweenSelected() {
        if (selectingAll || loading) return
        val targetAlbumId = selectedAlbumId
        val selectedSet = selectedOrder.toHashSet()
        val loadedIds = photos.map { it.id }.toHashSet()
        val hasSelectedOutsideLoaded = if (targetAlbumId == DeviceMediaRepository.ALL_ALBUMS_ID) {
            selectedOrder.any { it !in loadedIds }
        } else {
            selectedOrder.any { photoById[it]?.bucketId == targetAlbumId && it !in loadedIds }
        }

        if (!hasMore || !hasSelectedOutsideLoaded) {
            val toAdd = findUnselectedBetweenIds(photos.map { it.id }, selectedSet)
            if (toAdd.isNotEmpty()) {
                selectedOrder.addAll(toAdd)
            }
            return
        }

        selectingAll = true
        scope.launch {
            val allPhotos = mediaRepository.loadAllPhotosInAlbum(targetAlbumId)
            allPhotos.forEach { photoById[it.id] = it }
            val currentSelected = selectedOrder.toHashSet()
            val toAdd = findUnselectedBetweenIds(allPhotos.map { it.id }, currentSelected)
            if (toAdd.isNotEmpty()) {
                selectedOrder.addAll(toAdd)
            }
            selectingAll = false
        }
    }

    fun toggleSelectAllInCurrentAlbum() {
        if (selectingAll || loading) return
        if (allSelectedInCurrentAlbum) {
            if (selectedAlbumId == DeviceMediaRepository.ALL_ALBUMS_ID) {
                selectedOrder.clear()
            } else {
                selectedOrder.removeAll { photoById[it]?.bucketId == selectedAlbumId }
            }
            return
        }
        val targetAlbumId = selectedAlbumId
        selectingAll = true
        scope.launch {
            val allPhotos = if (!hasMore) {
                photos.toList()
            } else {
                mediaRepository.loadAllPhotosInAlbum(targetAlbumId)
            }
            val existing = selectedOrder.toHashSet()
            val toAdd = ArrayList<Long>()
            for (photo in allPhotos) {
                photoById[photo.id] = photo
                if (existing.add(photo.id)) {
                    toAdd.add(photo.id)
                }
            }
            if (toAdd.isNotEmpty()) {
                selectedOrder.addAll(toAdd)
            }
            selectingAll = false
        }
    }

    fun loadAlbum(albumId: String) {
        selectedAlbumId = albumId
        loading = true
        scope.launch {
            val page = mediaRepository.loadPhotosPage(albumId = albumId, offset = 0)
            photos.clear()
            photos.addAll(page.photos)
            page.photos.forEach { photoById[it.id] = it }
            hasMore = page.hasMore
            nextOffset = page.nextOffset
            loading = false
            gridState.scrollToItem(0)
        }
    }

    fun loadAllMedia() {
        scope.launch {
            val loadedAlbums = mediaRepository.loadAlbums()
            albums = loadedAlbums
            val validAlbumId = if (loadedAlbums.any { it.id == selectedAlbumId }) {
                selectedAlbumId
            } else {
                DeviceMediaRepository.ALL_ALBUMS_ID
            }
            if (validAlbumId != selectedAlbumId) {
                onAlbumSelected(validAlbumId)
            }
            loadAlbum(validAlbumId)
        }
    }

    fun loadNextPage() {
        if (loading || loadingMore || !hasMore) return
        loadingMore = true
        scope.launch {
            val page = mediaRepository.loadPhotosPage(albumId = selectedAlbumId, offset = nextOffset)
            photos.addAll(page.photos)
            page.photos.forEach { photoById[it.id] = it }
            hasMore = page.hasMore
            nextOffset = page.nextOffset
            loadingMore = false
        }
    }

    fun toggleSelection(id: Long) {
        val idx = selectedOrder.indexOf(id)
        if (idx >= 0) {
            selectedOrder.removeAt(idx)
        } else {
            selectedOrder.add(id)
        }
    }

    val permissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        accessLevel = MediaPermissions.accessLevel(context)
        hasVideoAccess = MediaPermissions.hasVideoAccess(context)
        if (accessLevel != MediaAccessLevel.NONE) {
            loadAllMedia()
        }
    }

    LaunchedEffect(Unit) {
        accessLevel = MediaPermissions.accessLevel(context)
        hasVideoAccess = MediaPermissions.hasVideoAccess(context)
        if (accessLevel != MediaAccessLevel.NONE) {
            loadAllMedia()
        }
    }

    val shouldLoadMore by remember {
        derivedStateOf {
            val total = gridState.layoutInfo.totalItemsCount
            val lastVisible = gridState.layoutInfo.visibleItemsInfo.lastOrNull()?.index ?: 0
            total > 0 && lastVisible >= total - 18
        }
    }
    LaunchedEffect(shouldLoadMore, hasMore, loading, loadingMore) {
        if (shouldLoadMore && hasMore && !loading && !loadingMore) {
            loadNextPage()
        }
    }

    BackHandler(enabled = lightboxIndex != null) {
        lightboxIndex = null
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Box(modifier = Modifier.fillMaxSize()) {
        Scaffold(
            modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
            topBar = {
                TopAppBar(
                    title = {
                        Column {
                            Text("Select Media", fontWeight = FontWeight.Bold)
                            if (selectedOrder.isNotEmpty()) {
                                Text(
                                    "${selectedOrder.size} selected",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.primary,
                                )
                            }
                        }
                    },
                    navigationIcon = {
                        IconButton(onClick = onBack) {
                            Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                        }
                    },
                    actions = {
                        if (selectedOrder.isNotEmpty()) {
                            TextButton(onClick = { selectedOrder.clear() }) {
                                Text("Clear")
                            }
                        }
                    },
                    scrollBehavior = scrollBehavior,
                )
            },
            bottomBar = {
                if (selectedOrder.isNotEmpty()) {
                    Surface(
                        tonalElevation = 3.dp,
                        shadowElevation = 6.dp,
                        color = MaterialTheme.colorScheme.surfaceContainer,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .navigationBarsPadding()
                                .padding(horizontal = 16.dp, vertical = 12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            val totalBytes = selectedOrder.sumOf { photoById[it]?.size ?: 0L }
                            val videoCount = selectedOrder.count { photoById[it]?.isVideo == true }
                            val photoCount = selectedOrder.size - videoCount
                            val countSummary = when {
                                videoCount > 0 && photoCount > 0 -> "$photoCount photo(s), $videoCount video(s)"
                                videoCount > 0 -> "$videoCount video(s)"
                                else -> "$photoCount photo(s)"
                            }
                            Column {
                                Text(
                                    countSummary,
                                    style = MaterialTheme.typography.titleSmall,
                                    fontWeight = FontWeight.Bold,
                                )
                                Text(
                                    UploadPolicy.formatBytes(totalBytes),
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            Button(
                                onClick = {
                                    val chosen = selectedOrder.mapNotNull { id ->
                                        photoById[id]?.let { p ->
                                            SelectedLocalPhoto(
                                                contentUri = p.uri.toString(),
                                                filename = p.filename,
                                                mimeType = p.mimeType,
                                                size = p.size,
                                            )
                                        }
                                    }
                                    onConfirmSelection(chosen)
                                },
                                shape = MaterialTheme.shapes.medium,
                            ) {
                                Text("Add ${selectedOrder.size} to Queue")
                            }
                        }
                    }
                }
            },
        ) { padding ->
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(padding),
            ) {
                if (accessLevel == MediaAccessLevel.NONE) {
                    EmptyStateView(
                        icon = Icons.Outlined.PhotoLibrary,
                        title = "Allow access to photos & videos",
                        subtitle = "Photo Vault reads original photos and videos directly from your device without modifying or compressing them.",
                        actionLabel = "Grant media access",
                        onAction = { permissionLauncher.launch(MediaPermissions.requiredRequestPermissions()) },
                        modifier = Modifier.fillMaxSize(),
                    )
                    return@Column
                }

                if (accessLevel == MediaAccessLevel.LIMITED || !hasVideoAccess) {
                    Surface(
                        color = PhotoVaultTheme.extendedColors.warningContainer,
                        contentColor = PhotoVaultTheme.extendedColors.onWarningContainer,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            modifier = Modifier.padding(horizontal = 16.dp, vertical = 8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Text(
                                text = if (accessLevel == MediaAccessLevel.LIMITED) {
                                    "Limited media access granted"
                                } else {
                                    "Allow video access to show videos"
                                },
                                style = MaterialTheme.typography.bodySmall,
                                modifier = Modifier.weight(1f),
                            )
                            TextButton(
                                onClick = { permissionLauncher.launch(MediaPermissions.requiredRequestPermissions()) },
                            ) {
                                Text(if (accessLevel == MediaAccessLevel.LIMITED) "Manage access" else "Allow")
                            }
                        }
                    }
                }

                // Album dropdown selector + Select all toggle
                if (albums.isNotEmpty()) {
                    var albumMenuExpanded by remember { mutableStateOf(false) }
                    val selectedAlbum = albums.firstOrNull { it.id == selectedAlbumId } ?: albums.first()
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.Top,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        ExposedDropdownMenuBox(
                            expanded = albumMenuExpanded,
                            onExpandedChange = { albumMenuExpanded = it },
                            modifier = Modifier.weight(1f),
                        ) {
                            OutlinedTextField(
                                value = "${selectedAlbum.name} (${selectedAlbum.count})",
                                onValueChange = {},
                                readOnly = true,
                                singleLine = true,
                                label = { Text("Album", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                                trailingIcon = {
                                    ExposedDropdownMenuDefaults.TrailingIcon(expanded = albumMenuExpanded)
                                },
                                colors = ExposedDropdownMenuDefaults.outlinedTextFieldColors(),
                                shape = MaterialTheme.shapes.medium,
                                modifier = Modifier
                                    .menuAnchor(MenuAnchorType.PrimaryNotEditable)
                                    .fillMaxWidth(),
                            )
                            ExposedDropdownMenu(
                                expanded = albumMenuExpanded,
                                onDismissRequest = { albumMenuExpanded = false },
                            ) {
                                albums.forEach { album ->
                                    val isSelected = album.id == selectedAlbumId
                                    DropdownMenuItem(
                                        text = {
                                            Text(
                                                text = "${album.name} (${album.count})",
                                                fontWeight = if (isSelected) FontWeight.SemiBold else FontWeight.Normal,
                                                maxLines = 1,
                                                overflow = TextOverflow.Ellipsis,
                                            )
                                        },
                                        trailingIcon = if (isSelected) {
                                            {
                                                Icon(
                                                    imageVector = Icons.Rounded.Check,
                                                    contentDescription = "Selected",
                                                    tint = MaterialTheme.colorScheme.primary,
                                                    modifier = Modifier.size(18.dp),
                                                )
                                            }
                                        } else {
                                            null
                                        },
                                        onClick = {
                                            albumMenuExpanded = false
                                            if (album.id != selectedAlbumId) {
                                                onAlbumSelected(album.id)
                                                loadAlbum(album.id)
                                            }
                                        },
                                        contentPadding = ExposedDropdownMenuDefaults.ItemContentPadding,
                                    )
                                }
                            }
                        }
                        OutlinedButton(
                            onClick = { toggleSelectAllInCurrentAlbum() },
                            enabled = !loading && !selectingAll && selectedAlbum.count > 0,
                            shape = MaterialTheme.shapes.medium,
                            contentPadding = PaddingValues(horizontal = 12.dp),
                            modifier = Modifier
                                .padding(top = 8.dp)
                                .height(56.dp),
                        ) {
                            if (selectingAll) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(16.dp),
                                    strokeWidth = 2.dp,
                                )
                            } else {
                                Text(
                                    text = if (allSelectedInCurrentAlbum) "Deselect" else "Select all",
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }

                // Contextual action to select all assets between already-selected assets
                AnimatedVisibility(visible = unselectedBetweenIds.isNotEmpty() && !loading) {
                    Surface(
                        color = MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.55f),
                        contentColor = MaterialTheme.colorScheme.onPrimaryContainer,
                        shape = MaterialTheme.shapes.medium,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(start = 12.dp, end = 12.dp, bottom = 8.dp),
                    ) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(start = 12.dp, end = 6.dp, top = 2.dp, bottom = 2.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.SelectAll,
                                contentDescription = null,
                                modifier = Modifier.size(18.dp),
                            )
                            Text(
                                text = "${unselectedBetweenIds.size} unselected between selection",
                                style = MaterialTheme.typography.bodySmall,
                                fontWeight = FontWeight.Medium,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            TextButton(
                                onClick = { selectBetweenSelected() },
                                enabled = !selectingAll,
                            ) {
                                Text(
                                    text = "Select",
                                    fontWeight = FontWeight.SemiBold,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }

                when {
                    loading -> {
                        Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                            CircularProgressIndicator()
                        }
                    }

                    photos.isEmpty() -> {
                        EmptyStateView(
                            icon = Icons.Outlined.Collections,
                            title = "No media in this album",
                            subtitle = "Choose another album or grant access to more photos and videos.",
                            modifier = Modifier.fillMaxSize(),
                        )
                    }

                    else -> {
                        LazyVerticalGrid(
                            state = gridState,
                            columns = GridCells.Fixed(3),
                            modifier = Modifier.fillMaxSize(),
                            contentPadding = PaddingValues(2.dp),
                            horizontalArrangement = Arrangement.spacedBy(2.dp),
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            itemsIndexed(
                                items = photos,
                                key = { _, item -> item.id },
                                contentType = { _, _ -> "photo_tile" },
                            ) { index, photo ->
                                val orderNumber by remember(photo.id) {
                                    derivedStateOf {
                                        val idx = selectedOrder.indexOf(photo.id)
                                        if (idx >= 0) idx + 1 else null
                                    }
                                }
                                GalleryPhotoTile(
                                    photo = photo,
                                    selectionNumber = orderNumber,
                                    onToggleSelect = { toggleSelection(photo.id) },
                                    onOpenPreview = { lightboxIndex = index },
                                )
                            }
                            if (loadingMore) {
                                item {
                                    Box(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .aspectRatio(1f),
                                        contentAlignment = Alignment.Center,
                                    ) {
                                        CircularProgressIndicator(modifier = Modifier.size(22.dp), strokeWidth = 2.dp)
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }

        // Full-screen swipeable lightbox preview
        val activeLightbox = lightboxIndex
        if (activeLightbox != null && photos.isNotEmpty()) {
            PhotoLightboxOverlay(
                photos = photos,
                initialIndex = activeLightbox.coerceIn(0, photos.lastIndex),
                selectedOrder = selectedOrder,
                onToggleSelect = { toggleSelection(it) },
                onClose = { lightboxIndex = null },
            )
        }
    }
}

@Composable
private fun GalleryPhotoTile(
    photo: DevicePhoto,
    selectionNumber: Int?,
    onToggleSelect: () -> Unit,
    onOpenPreview: () -> Unit,
) {
    val context = LocalContext.current
    val request = remember(photo.uri) {
        ImageRequest.Builder(context)
            .data(photo.uri)
            .size(360)
            .crossfade(false)
            .build()
    }
    val selected = selectionNumber != null

    Box(
        modifier = Modifier
            .aspectRatio(1f)
            .background(MaterialTheme.colorScheme.surfaceVariant)
            .clickable(onClick = onToggleSelect),
    ) {
        AsyncImage(
            model = request,
            contentDescription = photo.filename,
            contentScale = ContentScale.Crop,
            modifier = Modifier
                .fillMaxSize()
                .then(
                    if (selected) {
                        Modifier
                            .padding(4.dp)
                            .clip(MaterialTheme.shapes.small)
                    } else {
                        Modifier
                    },
                ),
        )

        if (selected) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .background(Color.Black.copy(alpha = 0.18f)),
            )
        }

        // Selection number badge (top-right)
        Box(
            modifier = Modifier
                .align(Alignment.TopEnd)
                .padding(6.dp)
                .size(24.dp)
                .clip(CircleShape)
                .background(
                    if (selected) MaterialTheme.colorScheme.primary else Color.Black.copy(alpha = 0.35f),
                )
                .border(
                    width = 1.5.dp,
                    color = if (selected) MaterialTheme.colorScheme.onPrimary else Color.White,
                    shape = CircleShape,
                ),
            contentAlignment = Alignment.Center,
        ) {
            if (selectionNumber != null) {
                Text(
                    text = selectionNumber.toString(),
                    color = MaterialTheme.colorScheme.onPrimary,
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = FontWeight.Bold,
                )
            }
        }

        // Centered play indicator on video tiles so videos stand out immediately while scrolling
        if (photo.isVideo) {
            Box(
                modifier = Modifier
                    .align(Alignment.Center)
                    .size(34.dp)
                    .clip(CircleShape)
                    .background(Color.Black.copy(alpha = 0.55f))
                    .border(1.dp, Color.White.copy(alpha = 0.85f), CircleShape),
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

        // Video badge with icon + duration (bottom-left)
        if (photo.isVideo) {
            Row(
                modifier = Modifier
                    .align(Alignment.BottomStart)
                    .padding(4.dp)
                    .clip(MaterialTheme.shapes.extraSmall)
                    .background(Color.Black.copy(alpha = 0.72f))
                    .padding(horizontal = 5.dp, vertical = 2.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(3.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.Videocam,
                    contentDescription = "Video",
                    tint = Color.White,
                    modifier = Modifier.size(12.dp),
                )
                Text(
                    text = if (photo.durationMs > 0L) formatVideoDuration(photo.durationMs) else "VIDEO",
                    color = Color.White,
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                )
            }
        }

        // Preview expand button (bottom-right)
        Box(
            modifier = Modifier
                .align(Alignment.BottomEnd)
                .padding(4.dp)
                .size(26.dp)
                .clip(CircleShape)
                .background(Color.Black.copy(alpha = 0.45f))
                .clickable(onClick = onOpenPreview),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                imageVector = Icons.Rounded.OpenInFull,
                contentDescription = "Preview",
                tint = Color.White,
                modifier = Modifier.size(14.dp),
            )
        }
    }
}

@Composable
private fun PhotoLightboxOverlay(
    photos: List<DevicePhoto>,
    initialIndex: Int,
    selectedOrder: List<Long>,
    onToggleSelect: (Long) -> Unit,
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    val pagerState = rememberPagerState(initialPage = initialIndex, pageCount = { photos.size })
    val currentPhoto = photos[pagerState.currentPage]
    val selectedNum = selectedOrder.indexOf(currentPhoto.id).takeIf { it >= 0 }?.plus(1)

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        HorizontalPager(
            state = pagerState,
            modifier = Modifier.fillMaxSize(),
        ) { page ->
            val photo = photos[page]
            var scale by remember(photo.id) { mutableStateOf(1f) }
            var offsetX by remember(photo.id) { mutableStateOf(0f) }
            var offsetY by remember(photo.id) { mutableStateOf(0f) }

            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .pointerInput(photo.id) {
                        detectTransformGestures { _, pan, zoom, _ ->
                            val newScale = (scale * zoom).coerceIn(1f, 4f)
                            scale = newScale
                            if (newScale > 1f) {
                                offsetX += pan.x
                                offsetY += pan.y
                            } else {
                                offsetX = 0f
                                offsetY = 0f
                            }
                        }
                    },
                contentAlignment = Alignment.Center,
            ) {
                AsyncImage(
                    model = photo.uri,
                    contentDescription = photo.filename,
                    contentScale = ContentScale.Fit,
                    modifier = Modifier
                        .fillMaxSize()
                        .graphicsLayer {
                            scaleX = scale
                            scaleY = scale
                            translationX = offsetX
                            translationY = offsetY
                        },
                )
                if (photo.isVideo) {
                    Box(
                        modifier = Modifier
                            .size(64.dp)
                            .clip(CircleShape)
                            .background(Color.Black.copy(alpha = 0.6f))
                            .border(2.dp, Color.White, CircleShape)
                            .clickable {
                                val intent = Intent(Intent.ACTION_VIEW).apply {
                                    setDataAndType(photo.uri, photo.mimeType.ifBlank { "video/*" })
                                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                                }
                                runCatching { context.startActivity(intent) }
                            },
                        contentAlignment = Alignment.Center,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.PlayArrow,
                            contentDescription = "Play video",
                            tint = Color.White,
                            modifier = Modifier.size(36.dp),
                        )
                    }
                }
            }
        }

        // Top overlay bar
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(Color.Black.copy(alpha = 0.55f))
                .statusBarsPadding()
                .padding(horizontal = 8.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            IconButton(onClick = onClose) {
                Icon(Icons.Rounded.Close, contentDescription = "Close preview", tint = Color.White)
            }
            Text(
                text = "${pagerState.currentPage + 1} / ${photos.size}",
                color = Color.White,
                style = MaterialTheme.typography.titleSmall,
            )
            IconButton(onClick = { onToggleSelect(currentPhoto.id) }) {
                Box(
                    modifier = Modifier
                        .size(28.dp)
                        .clip(CircleShape)
                        .background(if (selectedNum != null) MaterialTheme.colorScheme.primary else Color.Transparent)
                        .border(2.dp, if (selectedNum != null) MaterialTheme.colorScheme.onPrimary else Color.White, CircleShape),
                    contentAlignment = Alignment.Center,
                ) {
                    if (selectedNum != null) {
                        Icon(
                            Icons.Rounded.Check,
                            contentDescription = "Selected",
                            tint = MaterialTheme.colorScheme.onPrimary,
                            modifier = Modifier.size(16.dp),
                        )
                    }
                }
            }
        }

        // Bottom info strip
        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .fillMaxWidth()
                .background(Color.Black.copy(alpha = 0.6f))
                .navigationBarsPadding()
                .padding(horizontal = 16.dp, vertical = 12.dp),
        ) {
            Text(
                text = currentPhoto.filename,
                color = Color.White,
                style = MaterialTheme.typography.bodyMedium,
                fontWeight = FontWeight.SemiBold,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Spacer(Modifier.height(2.dp))
            val isSelectedItem = selectedNum != null
            Text(
                text = (if (currentPhoto.isVideo) "Video • " else "Photo • ") +
                    "${UploadPolicy.formatBytes(currentPhoto.size)}" +
                    (if (currentPhoto.isVideo && currentPhoto.durationMs > 0L) " • ${formatVideoDuration(currentPhoto.durationMs)}" else "") +
                    (if (currentPhoto.width > 0 && currentPhoto.height > 0) " • ${currentPhoto.width}×${currentPhoto.height}" else "") +
                    (if (currentPhoto.bucketName.isNotBlank()) " • ${currentPhoto.bucketName}" else "") +
                    (if (isSelectedItem) " • #$selectedNum" else ""),
                color = Color.White.copy(alpha = 0.8f),
                style = MaterialTheme.typography.bodySmall,
            )
        }
    }
}
