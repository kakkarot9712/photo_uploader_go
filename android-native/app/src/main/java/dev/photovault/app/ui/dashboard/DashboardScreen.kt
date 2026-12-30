package dev.photovault.app.ui.dashboard

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.browser.customtabs.CustomTabsIntent
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.OpenInNew
import androidx.compose.material.icons.outlined.CloudDone
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Sync
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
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
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.photovault.app.AppContainer
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.ui.components.BadgeTone
import dev.photovault.app.ui.components.ErrorBanner
import dev.photovault.app.ui.components.StatusBadge
import dev.photovault.app.ui.theme.PhotoVaultTheme
import kotlinx.coroutines.launch

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DashboardScreen(
    container: AppContainer,
    username: String,
    onGoToUpload: () -> Unit,
    onGoToPhotos: () -> Unit,
    onOpenUploadProgress: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    val usage by container.storageRepository.usage.collectAsState()
    val galleryStatus by container.gallerySyncRepository.status.collectAsState()
    val meta by container.metaRepository.meta.collectAsState()
    val settings by container.preferences.settings.collectAsState()
    val queue by container.uploadRepository.queue.collectAsState(initial = emptyList())

    var loading by remember { mutableStateOf(false) }
    var scanning by remember { mutableStateOf(false) }
    var errorMessage by remember { mutableStateOf<String?>(null) }

    fun refreshAll(forceUsage: Boolean = false) {
        if (loading) return
        loading = true
        errorMessage = null
        scope.launch {
            val metaRes = container.metaRepository.refresh()
            val usageRes = container.storageRepository.refresh(forceRefresh = forceUsage)
            val galRes = container.gallerySyncRepository.refresh()
            val firstErr = metaRes.exceptionOrNull() ?: usageRes.exceptionOrNull() ?: galRes.exceptionOrNull()
            if (firstErr != null) {
                errorMessage = firstErr.message ?: "Failed to load dashboard data."
            }
            loading = false
        }
    }

    LaunchedEffect(Unit) {
        refreshAll(forceUsage = false)
    }

    val immichUrl = remember(settings.immichUrlOverride, meta?.immichPublicUrl) {
        UploadPolicy.sanitizeDisplayUrl(settings.immichUrlOverride)
            .ifBlank { UploadPolicy.sanitizeDisplayUrl(meta?.immichPublicUrl) }
    }

    val queuedCount = remember(queue) {
        queue.count { it.state == "QUEUED" || it.state == "PREPARING" || it.state == "UPLOADING" || it.state == "VERIFYING" }
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = {
                    Column {
                        Text("Photo Vault", fontWeight = FontWeight.Bold)
                        Text(
                            text = "Signed in as $username",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                },
                actions = {
                    IconButton(onClick = { refreshAll(forceUsage = true) }, enabled = !loading) {
                        if (loading) {
                            CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                        } else {
                            Icon(Icons.Outlined.Refresh, contentDescription = "Refresh dashboard")
                        }
                    }
                },
                scrollBehavior = scrollBehavior,
            )
        },
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { padding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            if (!errorMessage.isNullOrBlank()) {
                item {
                    ErrorBanner(
                        message = errorMessage!!,
                        onRetry = { refreshAll(forceUsage = true) },
                    )
                }
            }

            // Storage Quota Card
            item {
                val report = usage
                val ratio = if (report != null && report.quotaBytes > 0L) {
                    (report.totalBytes.toFloat() / report.quotaBytes.toFloat()).coerceIn(0f, 1f)
                } else {
                    0f
                }
                val animatedRatio by animateFloatAsState(targetValue = ratio, label = "quotaProgress")
                val indicatorColor = when {
                    ratio > 0.9f -> MaterialTheme.colorScheme.error
                    ratio > 0.75f -> PhotoVaultTheme.extendedColors.warning
                    else -> MaterialTheme.colorScheme.primary
                }

                Card(
                    modifier = Modifier.fillMaxWidth(),
                    shape = MaterialTheme.shapes.large,
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                ) {
                    Column(modifier = Modifier.padding(18.dp)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Icon(
                                    Icons.Outlined.CloudDone,
                                    contentDescription = null,
                                    tint = MaterialTheme.colorScheme.primary,
                                )
                                Spacer(Modifier.width(8.dp))
                                Text(
                                    "Cloudflare R2 Storage",
                                    style = MaterialTheme.typography.titleMedium,
                                    fontWeight = FontWeight.SemiBold,
                                )
                            }
                            if (report != null && report.quotaBytes > 0L) {
                                StatusBadge(
                                    label = "${(ratio * 100).toInt()}%",
                                    tone = when {
                                        ratio > 0.9f -> BadgeTone.ERROR
                                        ratio > 0.75f -> BadgeTone.WARNING
                                        else -> BadgeTone.INFO
                                    },
                                )
                            }
                        }

                        Spacer(Modifier.height(14.dp))
                        LinearProgressIndicator(
                            progress = { animatedRatio },
                            color = indicatorColor,
                            trackColor = MaterialTheme.colorScheme.surfaceContainerHighest,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(10.dp)
                                .clip(RoundedCornerShape(999.dp)),
                        )
                        Spacer(Modifier.height(12.dp))

                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            MetricItem(
                                label = "Used",
                                value = report?.let { UploadPolicy.formatBytes(it.totalBytes) } ?: "—",
                            )
                            MetricItem(
                                label = "Remaining",
                                value = report?.let { UploadPolicy.formatBytes(it.remainingBytes) } ?: "—",
                            )
                            MetricItem(
                                label = "Objects",
                                value = report?.objectCount?.toString() ?: "—",
                            )
                        }
                        if (report != null && report.reservedBytes > 0L) {
                            Spacer(Modifier.height(10.dp))
                            Text(
                                text = "Reserved for pending uploads: ${UploadPolicy.formatBytes(report.reservedBytes)} (${report.pendingUploadCount} item(s))",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            }

            // Gallery Sync Card
            item {
                val gs = galleryStatus
                val (badgeLabel, badgeTone) = when {
                    gs == null -> "Loading" to BadgeTone.NEUTRAL
                    gs.syncInProgress -> "Syncing" to BadgeTone.INFO
                    gs.pending -> "Queued" to BadgeTone.WARNING
                    !gs.lastError.isNullOrBlank() -> "Retry pending" to BadgeTone.ERROR
                    else -> "Synced" to BadgeTone.SUCCESS
                }

                Card(
                    modifier = Modifier.fillMaxWidth(),
                    shape = MaterialTheme.shapes.large,
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                ) {
                    Column(modifier = Modifier.padding(18.dp)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Icon(Icons.Outlined.Sync, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
                                Spacer(Modifier.width(8.dp))
                                Text(
                                    "Immich Gallery Sync",
                                    style = MaterialTheme.typography.titleMedium,
                                    fontWeight = FontWeight.SemiBold,
                                )
                            }
                            StatusBadge(label = badgeLabel, tone = badgeTone)
                        }

                        Spacer(Modifier.height(10.dp))
                        Text(
                            text = "Last completed: ${UploadPolicy.formatRelativeTime(gs?.lastScanCompletedAt)}",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        if (!gs?.lastError.isNullOrBlank()) {
                            Spacer(Modifier.height(6.dp))
                            Text(
                                text = "Last error: ${gs?.lastError}",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.error,
                            )
                        }
                        if (!gs?.nextAttemptAt.isNullOrBlank() && gs?.pending == true) {
                            Spacer(Modifier.height(4.dp))
                            Text(
                                text = "Next attempt: ${UploadPolicy.formatRelativeTime(gs.nextAttemptAt)}",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }

                        Spacer(Modifier.height(14.dp))
                        Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                            OutlinedButton(
                                onClick = {
                                    scanning = true
                                    scope.launch {
                                        container.gallerySyncRepository.triggerScan()
                                            .onSuccess {
                                                snackbarHostState.showSnackbar("Gallery scan queued.")
                                            }
                                            .onFailure { e ->
                                                snackbarHostState.showSnackbar(e.message ?: "Scan failed.")
                                            }
                                        scanning = false
                                    }
                                },
                                enabled = !scanning,
                                modifier = Modifier.weight(1f),
                            ) {
                                if (scanning) {
                                    CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                                    Spacer(Modifier.width(6.dp))
                                } else {
                                    Icon(Icons.Outlined.Sync, contentDescription = null, modifier = Modifier.size(18.dp))
                                    Spacer(Modifier.width(6.dp))
                                }
                                Text("Trigger scan")
                            }
                            if (immichUrl.isNotBlank()) {
                                OutlinedButton(
                                    onClick = { openExternalUrl(context, immichUrl) },
                                    modifier = Modifier.weight(1f),
                                ) {
                                    Icon(Icons.AutoMirrored.Outlined.OpenInNew, contentDescription = null, modifier = Modifier.size(18.dp))
                                    Spacer(Modifier.width(6.dp))
                                    Text("Open Immich")
                                }
                            }
                        }
                    }
                }
            }

            // Quick Actions
            item {
                Card(
                    modifier = Modifier.fillMaxWidth(),
                    shape = MaterialTheme.shapes.large,
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
                ) {
                    Column(
                        modifier = Modifier.padding(18.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            "Quick Actions",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                        )
                        Button(
                            onClick = onGoToUpload,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(48.dp),
                            shape = MaterialTheme.shapes.medium,
                        ) {
                            Icon(Icons.Outlined.CloudUpload, contentDescription = null, modifier = Modifier.size(20.dp))
                            Spacer(Modifier.width(8.dp))
                            Text(
                                if (queuedCount > 0) "Upload Photos ($queuedCount active)" else "Upload Photos",
                                fontWeight = FontWeight.SemiBold,
                            )
                        }
                        if (queue.isNotEmpty()) {
                            OutlinedButton(
                                onClick = onOpenUploadProgress,
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .height(48.dp),
                                shape = MaterialTheme.shapes.medium,
                            ) {
                                Icon(Icons.Outlined.Sync, contentDescription = null, modifier = Modifier.size(20.dp))
                                Spacer(Modifier.width(8.dp))
                                Text(
                                    if (queuedCount > 0) "View Upload Progress ($queuedCount)" else "View Upload Progress",
                                )
                            }
                        }
                        OutlinedButton(
                            onClick = onGoToPhotos,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(48.dp),
                            shape = MaterialTheme.shapes.medium,
                        ) {
                            Icon(Icons.Outlined.PhotoLibrary, contentDescription = null, modifier = Modifier.size(20.dp))
                            Spacer(Modifier.width(8.dp))
                            Text("Browse R2 Library")
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun MetricItem(label: String, value: String) {
    Column {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Text(
            text = value,
            style = MaterialTheme.typography.titleMedium,
            fontWeight = FontWeight.Bold,
        )
    }
}

private fun openExternalUrl(context: Context, url: String) {
    val uri = Uri.parse(url)
    try {
        CustomTabsIntent.Builder().build().launchUrl(context, uri)
    } catch (_: Exception) {
        context.startActivity(Intent(Intent.ACTION_VIEW, uri))
    }
}
