package dev.photovault.app.ui.uploadprogress

import android.Manifest
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.DeleteSweep
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.WarningAmber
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
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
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
import dev.photovault.app.ui.components.BadgeTone
import dev.photovault.app.ui.components.ConfirmDeleteDialog
import dev.photovault.app.ui.components.EmptyStateView
import dev.photovault.app.ui.components.StatusBadge
import dev.photovault.app.ui.theme.PhotoVaultTheme
import kotlinx.coroutines.launch

data class UploadProgressGroups(
    val inProgress: List<UploadQueueEntity>,
    val queued: List<UploadQueueEntity>,
    val needsAttention: List<UploadQueueEntity>,
    val completed: List<UploadQueueEntity>,
) {
    val orderedAll: List<UploadQueueEntity>
        get() = inProgress + queued + needsAttention + completed
}

/**
 * Returns a rank for displaying items in order:
 * in-progress first, then queued, then failed/cancelled, then completed at the bottom.
 */
fun uploadProgressRank(state: String): Int = when (state) {
    UploadState.UPLOADING -> 0
    UploadState.VERIFYING -> 1
    UploadState.PREPARING -> 2
    UploadState.QUEUED -> 3
    UploadState.FAILED -> 4
    UploadState.CANCELLED -> 5
    UploadState.COMPLETED -> 6
    else -> 7
}

fun sortUploadQueueForProgress(items: List<UploadQueueEntity>): List<UploadQueueEntity> {
    return items.sortedWith(
        compareBy<UploadQueueEntity> { uploadProgressRank(it.state) }
            .thenBy { item ->
                when (item.state) {
                    UploadState.QUEUED -> item.createdAt
                    else -> -item.updatedAt
                }
            }
            .thenBy { it.id },
    )
}

fun groupUploadQueueForProgress(items: List<UploadQueueEntity>): UploadProgressGroups {
    val sorted = sortUploadQueueForProgress(items)
    return UploadProgressGroups(
        inProgress = sorted.filter { it.state in UploadState.ACTIVE },
        queued = sorted.filter { it.state == UploadState.QUEUED },
        needsAttention = sorted.filter { it.state in UploadState.RETRYABLE },
        completed = sorted.filter { it.state == UploadState.COMPLETED },
    )
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun UploadProgressScreen(
    container: AppContainer,
    onBack: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    val queue by container.uploadRepository.queue.collectAsState(initial = emptyList())
    val workerRunning by container.uploadScheduler.isUploading.collectAsState(initial = false)
    var showClearMenu by remember { mutableStateOf(false) }
    var showClearAllDialog by remember { mutableStateOf(false) }

    val groups = remember(queue) { groupUploadQueueForProgress(queue) }
    val inProgressCount = groups.inProgress.size
    val queuedCount = groups.queued.size
    val failedCount = groups.needsAttention.size
    val completedCount = groups.completed.size

    val totalBytes = remember(queue) { queue.sumOf { it.size.coerceAtLeast(0L) } }
    val uploadedBytes = remember(queue) {
        queue.sumOf { item ->
            when {
                item.state == UploadState.COMPLETED -> item.size.coerceAtLeast(0L)
                item.state in UploadState.ACTIVE -> item.bytesUploaded.coerceIn(0L, item.size.coerceAtLeast(0L))
                else -> 0L
            }
        }
    }
    val overallProgress = if (totalBytes > 0L) {
        (uploadedBytes.toFloat() / totalBytes.toFloat()).coerceIn(0f, 1f)
    } else if (queue.isNotEmpty()) {
        completedCount.toFloat() / queue.size.toFloat()
    } else {
        0f
    }
    val animatedOverallProgress by animateFloatAsState(
        targetValue = overallProgress,
        label = "overallUploadProgress",
    )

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

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = {
                    Column {
                        Text("Upload Progress", fontWeight = FontWeight.Bold)
                        if (queue.isNotEmpty()) {
                            Text(
                                text = when {
                                    inProgressCount > 0 -> "$inProgressCount uploading • $completedCount/${queue.size} done"
                                    queuedCount > 0 -> "$queuedCount queued • $completedCount/${queue.size} done"
                                    else -> "$completedCount of ${queue.size} completed"
                                },
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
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
                    if (queue.isNotEmpty()) {
                        Box {
                            IconButton(onClick = { showClearMenu = true }) {
                                Icon(Icons.Outlined.DeleteSweep, contentDescription = "Clear queue options")
                            }
                            DropdownMenu(
                                expanded = showClearMenu,
                                onDismissRequest = { showClearMenu = false },
                            ) {
                                if (completedCount > 0) {
                                    DropdownMenuItem(
                                        text = { Text("Clear completed") },
                                        onClick = {
                                            showClearMenu = false
                                            scope.launch {
                                                container.uploadRepository.clearCompleted()
                                                snackbarHostState.showSnackbar("Cleared completed items.")
                                            }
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
        if (queue.isEmpty()) {
            EmptyStateView(
                icon = Icons.Outlined.CloudUpload,
                title = "No uploads in queue",
                subtitle = "Selected photos will appear here in order: in progress, queued, and completed.",
                actionLabel = "Back to Upload",
                onAction = onBack,
                modifier = Modifier
                    .fillMaxSize()
                    .padding(padding),
            )
            return@Scaffold
        }

        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            // Overall progress summary card
            item(key = "summary") {
                Card(
                    modifier = Modifier.fillMaxWidth(),
                    shape = MaterialTheme.shapes.large,
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                ) {
                    Column(modifier = Modifier.padding(16.dp)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Text(
                                text = when {
                                    inProgressCount > 0 || workerRunning -> "Uploading originals…"
                                    queuedCount > 0 -> "Ready to upload"
                                    failedCount > 0 -> "Finished with errors"
                                    else -> "All uploads complete"
                                },
                                style = MaterialTheme.typography.titleMedium,
                                fontWeight = FontWeight.SemiBold,
                            )
                            Text(
                                text = "${(overallProgress * 100).toInt()}%",
                                style = MaterialTheme.typography.titleSmall,
                                fontWeight = FontWeight.Bold,
                                color = MaterialTheme.colorScheme.primary,
                            )
                        }

                        Spacer(Modifier.height(10.dp))
                        LinearProgressIndicator(
                            progress = { animatedOverallProgress },
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(8.dp)
                                .clip(RoundedCornerShape(999.dp)),
                        )
                        Spacer(Modifier.height(10.dp))

                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            CountMetric(label = "In progress", value = inProgressCount)
                            CountMetric(label = "Queued", value = queuedCount)
                            if (failedCount > 0) {
                                CountMetric(label = "Failed", value = failedCount, isError = true)
                            }
                            CountMetric(label = "Completed", value = completedCount)
                        }

                        if (totalBytes > 0L) {
                            Spacer(Modifier.height(8.dp))
                            Text(
                                text = "${UploadPolicy.formatBytes(uploadedBytes)} of ${UploadPolicy.formatBytes(totalBytes)}",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }

                        if (inProgressCount > 0 || workerRunning || queuedCount > 0 || failedCount > 0) {
                            Spacer(Modifier.height(12.dp))
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                            ) {
                                if (workerRunning || inProgressCount > 0) {
                                    OutlinedButton(
                                        onClick = {
                                            container.uploadScheduler.cancelAll()
                                            scope.launch { container.uploadRepository.cancelAll() }
                                        },
                                        shape = MaterialTheme.shapes.medium,
                                        modifier = Modifier.weight(1f),
                                    ) {
                                        Text("Cancel all", maxLines = 1)
                                    }
                                } else if (queuedCount > 0) {
                                    Button(
                                        onClick = { startUploadWork() },
                                        shape = MaterialTheme.shapes.medium,
                                        modifier = Modifier.weight(1f),
                                    ) {
                                        Icon(Icons.Outlined.CloudUpload, contentDescription = null, modifier = Modifier.size(18.dp))
                                        Spacer(Modifier.width(6.dp))
                                        Text("Start ($queuedCount)", maxLines = 1)
                                    }
                                }
                                if (failedCount > 0 && inProgressCount == 0 && !workerRunning) {
                                    OutlinedButton(
                                        onClick = {
                                            scope.launch {
                                                container.uploadRepository.retryAllFailed()
                                                startUploadWork()
                                            }
                                        },
                                        shape = MaterialTheme.shapes.medium,
                                        modifier = Modifier.weight(1f),
                                    ) {
                                        Icon(Icons.Outlined.Refresh, contentDescription = null, modifier = Modifier.size(18.dp))
                                        Spacer(Modifier.width(6.dp))
                                        Text("Retry failed", maxLines = 1)
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // 1. In progress section (always at top)
            if (groups.inProgress.isNotEmpty()) {
                item(key = "header_in_progress") {
                    SectionHeader(title = "In progress", count = groups.inProgress.size)
                }
                items(groups.inProgress, key = { it.id }) { item ->
                    UploadProgressItemCard(
                        item = item,
                        onCancel = { scope.launch { container.uploadRepository.cancelItem(item.id) } },
                        onRetry = {},
                        onRemove = {},
                        modifier = Modifier.animateItem(),
                    )
                }
            }

            // 2. Queued section
            if (groups.queued.isNotEmpty()) {
                item(key = "header_queued") {
                    SectionHeader(title = "Queued", count = groups.queued.size)
                }
                items(groups.queued, key = { it.id }) { item ->
                    UploadProgressItemCard(
                        item = item,
                        onCancel = { scope.launch { container.uploadRepository.cancelItem(item.id) } },
                        onRetry = {},
                        onRemove = { scope.launch { container.uploadRepository.removeItem(item.id) } },
                        modifier = Modifier.animateItem(),
                    )
                }
            }

            // 3. Needs attention (failed / cancelled)
            if (groups.needsAttention.isNotEmpty()) {
                item(key = "header_failed") {
                    SectionHeader(title = "Needs attention", count = groups.needsAttention.size)
                }
                items(groups.needsAttention, key = { it.id }) { item ->
                    UploadProgressItemCard(
                        item = item,
                        onCancel = {},
                        onRetry = {
                            scope.launch {
                                container.uploadRepository.retryItem(item.id)
                                startUploadWork()
                            }
                        },
                        onRemove = { scope.launch { container.uploadRepository.removeItem(item.id) } },
                        modifier = Modifier.animateItem(),
                    )
                }
            }

            // 4. Completed section (always at bottom)
            if (groups.completed.isNotEmpty()) {
                item(key = "header_completed") {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(top = 6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "Completed (${groups.completed.size})",
                            style = MaterialTheme.typography.titleSmall,
                            fontWeight = FontWeight.SemiBold,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        TextButton(
                            onClick = { scope.launch { container.uploadRepository.clearCompleted() } },
                            contentPadding = PaddingValues(horizontal = 8.dp, vertical = 2.dp),
                        ) {
                            Text("Clear", style = MaterialTheme.typography.labelMedium)
                        }
                    }
                }
                items(groups.completed, key = { it.id }) { item ->
                    UploadProgressItemCard(
                        item = item,
                        onCancel = {},
                        onRetry = {},
                        onRemove = { scope.launch { container.uploadRepository.removeItem(item.id) } },
                        modifier = Modifier.animateItem(),
                    )
                }
            }
        }
    }

    if (showClearAllDialog) {
        val isActive = inProgressCount > 0 || workerRunning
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
private fun SectionHeader(title: String, count: Int) {
    Text(
        text = "$title ($count)",
        style = MaterialTheme.typography.titleSmall,
        fontWeight = FontWeight.SemiBold,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = 6.dp),
    )
}

@Composable
private fun CountMetric(
    label: String,
    value: Int,
    isError: Boolean = false,
) {
    Column {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Text(
            text = value.toString(),
            style = MaterialTheme.typography.titleMedium,
            fontWeight = FontWeight.Bold,
            color = if (isError) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurface,
        )
    }
}

@Composable
private fun UploadProgressItemCard(
    item: UploadQueueEntity,
    onCancel: () -> Unit,
    onRetry: () -> Unit,
    onRemove: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val (badgeLabel, badgeTone) = when (item.state) {
        UploadState.COMPLETED -> "Verified" to BadgeTone.SUCCESS
        UploadState.UPLOADING -> "Uploading" to BadgeTone.INFO
        UploadState.PREPARING -> "Preparing" to BadgeTone.INFO
        UploadState.VERIFYING -> "Verifying" to BadgeTone.INFO
        UploadState.FAILED -> "Failed" to BadgeTone.ERROR
        UploadState.CANCELLED -> "Cancelled" to BadgeTone.WARNING
        else -> "Queued" to BadgeTone.NEUTRAL
    }

    val isActive = item.state in UploadState.ACTIVE
    val isCompleted = item.state == UploadState.COMPLETED

    Card(
        modifier = modifier.fillMaxWidth(),
        shape = MaterialTheme.shapes.medium,
        colors = CardDefaults.cardColors(
            containerColor = if (isActive) {
                MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.25f)
            } else {
                MaterialTheme.colorScheme.surfaceContainerLow
            },
        ),
        border = BorderStroke(
            width = 1.dp,
            color = if (isActive) {
                MaterialTheme.colorScheme.primary.copy(alpha = 0.5f)
            } else {
                MaterialTheme.colorScheme.outlineVariant
            },
        ),
    ) {
        Column(modifier = Modifier.padding(12.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                AsyncImage(
                    model = ImageRequest.Builder(context)
                        .data(Uri.parse(item.contentUri))
                        .size(160)
                        .build(),
                    contentDescription = item.filename,
                    contentScale = ContentScale.Crop,
                    alpha = if (isCompleted) 0.85f else 1f,
                    modifier = Modifier
                        .size(52.dp)
                        .clip(MaterialTheme.shapes.small)
                        .background(MaterialTheme.colorScheme.surfaceVariant),
                )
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
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = if (item.state == UploadState.UPLOADING) {
                                "${UploadPolicy.formatBytes(item.bytesUploaded)} / ${UploadPolicy.formatBytes(item.size)}"
                            } else {
                                UploadPolicy.formatBytes(item.size)
                            },
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        if (item.state == UploadState.UPLOADING) {
                            Text(
                                text = "${(item.progressFraction * 100).toInt()}%",
                                style = MaterialTheme.typography.labelMedium,
                                fontWeight = FontWeight.Bold,
                                color = MaterialTheme.colorScheme.primary,
                                maxLines = 1,
                                softWrap = false,
                            )
                        }
                    }
                    Spacer(Modifier.height(4.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        StatusBadge(label = badgeLabel, tone = badgeTone)
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                            modifier = Modifier.weight(1f, fill = false),
                        ) {
                            Icon(
                                Icons.Outlined.Folder,
                                contentDescription = null,
                                modifier = Modifier.size(13.dp),
                                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(
                                text = UploadPolicy.folderDisplayLabel(item.folder),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
                when {
                    isActive -> {
                        IconButton(onClick = onCancel) {
                            Icon(Icons.Outlined.Close, contentDescription = "Cancel")
                        }
                    }

                    item.state in UploadState.RETRYABLE -> {
                        IconButton(onClick = onRetry) {
                            Icon(Icons.Outlined.Refresh, contentDescription = "Retry")
                        }
                        IconButton(onClick = onRemove) {
                            Icon(Icons.Outlined.Close, contentDescription = "Remove")
                        }
                    }

                    else -> {
                        IconButton(onClick = onRemove) {
                            Icon(Icons.Outlined.Close, contentDescription = "Remove")
                        }
                    }
                }
            }

            if (isActive) {
                Spacer(Modifier.height(8.dp))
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

            if (!item.gallerySyncError.isNullOrBlank() && isCompleted) {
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
