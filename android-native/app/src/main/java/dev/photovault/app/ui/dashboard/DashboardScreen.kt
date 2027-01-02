package dev.photovault.app.ui.dashboard

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.browser.customtabs.CustomTabsIntent
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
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
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.OpenInNew
import androidx.compose.material.icons.outlined.CloudDone
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.Memory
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
import androidx.compose.runtime.DisposableEffect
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
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.photovault.app.AppContainer
import dev.photovault.app.core.model.CacheWarmStatus
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.ui.components.BadgeTone
import dev.photovault.app.ui.components.ConfirmDeleteDialog
import dev.photovault.app.ui.components.ErrorBanner
import dev.photovault.app.ui.components.StatusBadge
import dev.photovault.app.ui.theme.PhotoVaultTheme
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import okhttp3.WebSocket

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
    val stagingStatus by container.storageRepository.staging.collectAsState()
    val galleryStatus by container.gallerySyncRepository.status.collectAsState()
    val meta by container.metaRepository.meta.collectAsState()
    val settings by container.preferences.settings.collectAsState()
    val queue by container.uploadRepository.queue.collectAsState(initial = emptyList())

    var loading by remember { mutableStateOf(false) }
    var scanning by remember { mutableStateOf(false) }
    var warmingCache by remember { mutableStateOf(false) }
    var flushingMemory by remember { mutableStateOf(false) }
    var confirmFlushStaging by remember { mutableStateOf(false) }
    var flushingStaging by remember { mutableStateOf(false) }
    var verifyingStaging by remember { mutableStateOf(false) }
    var errorMessage by remember { mutableStateOf<String?>(null) }
    var wsConnected by remember { mutableStateOf(false) }
    var cacheWarmStatus by remember { mutableStateOf<CacheWarmStatus?>(null) }
    var activeWebSocket by remember { mutableStateOf<WebSocket?>(null) }

    fun refreshAll(forceUsage: Boolean = false) {
        if (loading) return
        loading = true
        errorMessage = null
        activeWebSocket?.send("""{"type":"refresh"}""")
        scope.launch {
            coroutineScope {
                val metaDef = async { container.metaRepository.refresh() }
                val usageDef = async { container.storageRepository.refresh(forceRefresh = forceUsage) }
                val galDef = async { container.gallerySyncRepository.refresh() }
                val stagingDef = async { container.storageRepository.refreshStaging() }
                val metaRes = metaDef.await()
                val usageRes = usageDef.await()
                val galRes = galDef.await()
                stagingDef.await()
                val firstErr = metaRes.exceptionOrNull() ?: usageRes.exceptionOrNull() ?: galRes.exceptionOrNull()
                if (firstErr != null && !wsConnected) {
                    errorMessage = firstErr.message ?: "Failed to load dashboard data."
                }
            }
            loading = false
        }
    }

    // Load metadata once in background without blocking WebSocket snapshots.
    LaunchedEffect(Unit) {
        if (meta == null) {
            container.metaRepository.refresh()
        }
    }

    // Maintain a live authenticated WebSocket stream while the Dashboard is on screen.
    // Falls back to one parallel REST load only if the WebSocket fails to connect.
    DisposableEffect(Unit) {
        var disposed = false
        var fallbackLoaded = false
        var currentSocket: WebSocket? = null

        val supervisorJob = scope.launch {
            var retryMs = 2_000L
            while (!disposed) {
                var closed = false
                val socket = container.apiClient.openDashboardWebSocket(
                    onSnapshot = { snap ->
                        snap.usage?.let { container.storageRepository.applyUsage(it) }
                        snap.gallery?.let { container.gallerySyncRepository.applyStatus(it) }
                        snap.staging?.let { container.storageRepository.applyStaging(it) }
                        snap.cacheWarm?.let { cacheWarmStatus = it }
                        errorMessage = null
                        retryMs = 2_000L
                    },
                    onConnectedChange = { connected ->
                        wsConnected = connected
                        if (connected) {
                            errorMessage = null
                            retryMs = 2_000L
                        }
                    },
                    onClosedOrFailure = { err ->
                        closed = true
                        if (!disposed && !fallbackLoaded && err != null) {
                            fallbackLoaded = true
                            refreshAll(forceUsage = false)
                        }
                    },
                )
                currentSocket = socket
                activeWebSocket = socket
                if (socket == null) {
                    if (!fallbackLoaded) {
                        fallbackLoaded = true
                        refreshAll(forceUsage = false)
                    }
                    delay(retryMs)
                    retryMs = (retryMs * 2).coerceAtMost(10_000L)
                    continue
                }
                while (!disposed && !closed) {
                    delay(500L)
                }
                currentSocket?.cancel()
                currentSocket = null
                activeWebSocket = null
                if (!disposed) {
                    delay(retryMs)
                    retryMs = (retryMs * 2).coerceAtMost(10_000L)
                }
            }
        }

        onDispose {
            disposed = true
            supervisorJob.cancel()
            currentSocket?.close(1000, "Dashboard closed")
            activeWebSocket = null
            wsConnected = false
        }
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
                            text = if (wsConnected) "Signed in as $username • Live" else "Signed in as $username",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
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
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                modifier = Modifier.weight(1f),
                            ) {
                                Icon(Icons.Outlined.Sync, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
                                Spacer(Modifier.width(8.dp))
                                Text(
                                    "Immich Gallery Sync",
                                    style = MaterialTheme.typography.titleMedium,
                                    fontWeight = FontWeight.SemiBold,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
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
                        val cw = cacheWarmStatus
                        if (cw != null) {
                            Spacer(Modifier.height(4.dp))
                            val cacheText = when (cw.state) {
                                "warming" -> "rclone cache: Warming directory tree…"
                                "ready" -> {
                                    val dur = if (cw.durationMs > 0L) " (${(cw.durationMs / 1000.0).let { if (it < 1.0) "${cw.durationMs}ms" else String.format("%.1fs", it) }})" else ""
                                    "rclone cache: Ready • ${UploadPolicy.formatRelativeTime(cw.lastWarmedAt)}$dur"
                                }
                                "error" -> "rclone cache: Error (${cw.lastError ?: "failed"})"
                                else -> "rclone cache: Idle"
                            }
                            Text(
                                text = cacheText,
                                style = MaterialTheme.typography.bodySmall,
                                color = when (cw.state) {
                                    "warming" -> MaterialTheme.colorScheme.primary
                                    "error" -> MaterialTheme.colorScheme.error
                                    else -> MaterialTheme.colorScheme.onSurfaceVariant
                                },
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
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
                                                snackbarHostState.showSnackbar("Immich scan & album sync queued.")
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
                                Text("Scan & sync albums", maxLines = 1, overflow = TextOverflow.Ellipsis)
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
                        Spacer(Modifier.height(8.dp))
                        val isWarming = warmingCache || cacheWarmStatus?.state == "warming"
                        OutlinedButton(
                            onClick = {
                                warmingCache = true
                                scope.launch {
                                    container.gallerySyncRepository.warmCache()
                                        .onSuccess { res ->
                                            cacheWarmStatus = res.status
                                            snackbarHostState.showSnackbar(
                                                if (res.started) "Building rclone data path cache in background…"
                                                else "rclone cache build is already running.",
                                            )
                                        }
                                        .onFailure { e ->
                                            snackbarHostState.showSnackbar(e.message ?: "Failed to start rclone cache build.")
                                        }
                                    warmingCache = false
                                }
                            },
                            enabled = !isWarming,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            if (isWarming) {
                                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                                Spacer(Modifier.width(6.dp))
                                Text("Building rclone cache…")
                            } else {
                                Icon(Icons.Outlined.Refresh, contentDescription = null, modifier = Modifier.size(18.dp))
                                Spacer(Modifier.width(6.dp))
                                Text("Build rclone cache")
                            }
                        }
                    }
                }
            }

            // Memory & Mount Activity Card (mergerfs / rclone / photo-vault leak monitor)
            val memSnap = stagingStatus?.memory
            if (memSnap != null) {
                item {
                    val sysRatio = if (memSnap.system.totalBytes > 0L) {
                        (memSnap.system.usedBytes.toFloat() / memSnap.system.totalBytes.toFloat()).coerceIn(0f, 1f)
                    } else {
                        0f
                    }
                    val ramColor = when {
                        sysRatio > 0.85f -> MaterialTheme.colorScheme.error
                        sysRatio > 0.70f -> PhotoVaultTheme.extendedColors.warning
                        else -> MaterialTheme.colorScheme.primary
                    }
                    val windowLabel = formatWindowLabel(memSnap.windowSeconds)
                    val hist = memSnap.history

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
                                    Icon(Icons.Outlined.Memory, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
                                    Spacer(Modifier.width(8.dp))
                                    Text(
                                        "Memory & Mount Activity",
                                        style = MaterialTheme.typography.titleMedium,
                                        fontWeight = FontWeight.SemiBold,
                                    )
                                }
                                StatusBadge(
                                    label = if (!memSnap.leakWarning.isNullOrBlank()) "Check leak" else "Stable",
                                    tone = if (!memSnap.leakWarning.isNullOrBlank()) BadgeTone.WARNING else BadgeTone.SUCCESS,
                                )
                            }

                            if (!memSnap.supported) {
                                Spacer(Modifier.height(8.dp))
                                Text(
                                    text = memSnap.unavailableMsg ?: "Memory telemetry unavailable on this host.",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            } else {
                                if (!memSnap.leakWarning.isNullOrBlank()) {
                                    Spacer(Modifier.height(8.dp))
                                    Text(
                                        text = memSnap.leakWarning,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = PhotoVaultTheme.extendedColors.warning,
                                    )
                                }

                                Spacer(Modifier.height(10.dp))
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                ) {
                                    Text(
                                        "Host RAM (${(sysRatio * 100).toInt()}%)",
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                    Text(
                                        "${UploadPolicy.formatBytes(memSnap.system.usedBytes)} / ${UploadPolicy.formatBytes(memSnap.system.totalBytes)}",
                                        style = MaterialTheme.typography.labelSmall,
                                        fontWeight = FontWeight.SemiBold,
                                    )
                                }
                                Spacer(Modifier.height(6.dp))
                                LinearProgressIndicator(
                                    progress = { sysRatio },
                                    color = ramColor,
                                    trackColor = MaterialTheme.colorScheme.surfaceContainerHighest,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .height(8.dp)
                                        .clip(RoundedCornerShape(999.dp)),
                                )
                                Spacer(Modifier.height(4.dp))
                                Text(
                                    text = "Cache: ${UploadPolicy.formatBytes(memSnap.system.cachedBytes)} • Free: ${UploadPolicy.formatBytes(memSnap.system.availableBytes)} • Window: $windowLabel (${hist.size} pts)",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )

                                Spacer(Modifier.height(12.dp))
                                ProcessMemoryRow(
                                    name = "mergerfs",
                                    rssText = if (memSnap.mergerfs.found) UploadPolicy.formatBytes(memSnap.mergerfs.rssBytes) else "—",
                                    deltaText = if (memSnap.mergerfs.found) formatSignedBytes(memSnap.mergerfs.deltaBytes) else "not found",
                                    metaText = if (memSnap.mergerfs.found) {
                                        "PID ${memSnap.mergerfs.pid ?: "?"} • ${memSnap.mergerfs.threads} threads" +
                                            if (memSnap.mergerfs.swapBytes > 0L) " • swap ${UploadPolicy.formatBytes(memSnap.mergerfs.swapBytes)}" else ""
                                    } else {
                                        "Daemon not visible in /proc"
                                    },
                                    values = hist.map { it.mergerfsRssBytes },
                                    lineColor = MaterialTheme.colorScheme.primary,
                                )
                                Spacer(Modifier.height(8.dp))
                                ProcessMemoryRow(
                                    name = "rclone",
                                    rssText = if (memSnap.rclone.found) UploadPolicy.formatBytes(memSnap.rclone.rssBytes) else "—",
                                    deltaText = if (memSnap.rclone.found) formatSignedBytes(memSnap.rclone.deltaBytes) else "not found",
                                    metaText = if (memSnap.rclone.found) {
                                        "PID ${memSnap.rclone.pid ?: "?"} • ${memSnap.rclone.threads} threads" +
                                            if (memSnap.rclone.swapBytes > 0L) " • swap ${UploadPolicy.formatBytes(memSnap.rclone.swapBytes)}" else ""
                                    } else {
                                        "Daemon not visible in /proc"
                                    },
                                    values = hist.map { it.rcloneRssBytes },
                                    lineColor = PhotoVaultTheme.extendedColors.success,
                                )
                                Spacer(Modifier.height(8.dp))
                                ProcessMemoryRow(
                                    name = "photo-vault",
                                    rssText = UploadPolicy.formatBytes(memSnap.photoVault.rssBytes),
                                    deltaText = formatSignedBytes(memSnap.photoVault.deltaBytes),
                                    metaText = "Heap ${UploadPolicy.formatBytes(memSnap.photoVault.goHeapAllocBytes)} • ${memSnap.photoVault.goroutines} goroutines",
                                    values = hist.map { it.photoVaultRssBytes },
                                    lineColor = MaterialTheme.colorScheme.tertiary,
                                )

                                Spacer(Modifier.height(12.dp))
                                Text(
                                    text = "Releases unused Go heap back to the OS. Linux page cache is reclaimed automatically.",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                                Spacer(Modifier.height(8.dp))
                                Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                                    OutlinedButton(
                                        onClick = {
                                            flushingMemory = true
                                            scope.launch {
                                                container.storageRepository.flushMemory(clearRcloneCache = false)
                                                    .onSuccess { res ->
                                                        snackbarHostState.showSnackbar(
                                                            "Go memory flushed (${UploadPolicy.formatBytes(res.freedGoHeapBytes)} freed).",
                                                        )
                                                    }
                                                    .onFailure { e ->
                                                        snackbarHostState.showSnackbar(e.message ?: "Memory flush failed.")
                                                    }
                                                flushingMemory = false
                                            }
                                        },
                                        enabled = !flushingMemory,
                                        contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                                        modifier = Modifier.weight(1f),
                                    ) {
                                        if (flushingMemory) {
                                            CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                                            Spacer(Modifier.width(6.dp))
                                        }
                                        Text("Flush RAM", maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis)
                                    }
                                    OutlinedButton(
                                        onClick = {
                                            flushingMemory = true
                                            scope.launch {
                                                container.storageRepository.flushMemory(clearRcloneCache = true)
                                                    .onSuccess { res ->
                                                        val freed = UploadPolicy.formatBytes(res.freedGoHeapBytes)
                                                        val msg = when {
                                                            !res.rcloneError.isNullOrBlank() -> "Go flushed ($freed), ${res.rcloneError}"
                                                            res.rcloneCacheCleared -> "Flushed ($freed + rclone cache cleared)."
                                                            else -> "Go memory flushed ($freed freed)."
                                                        }
                                                        snackbarHostState.showSnackbar(msg)
                                                    }
                                                    .onFailure { e ->
                                                        snackbarHostState.showSnackbar(e.message ?: "Memory flush failed.")
                                                    }
                                                flushingMemory = false
                                            }
                                        },
                                        enabled = !flushingMemory,
                                        contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                                        modifier = Modifier.weight(1f),
                                    ) {
                                        Text("RAM + rclone", maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis)
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // Local-First Staging Card (when enabled)
            if (stagingStatus?.enabled == true) {
                val st = stagingStatus!!.staging
                item {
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
                                Text(
                                    "Local-First Staging",
                                    style = MaterialTheme.typography.titleMedium,
                                    fontWeight = FontWeight.SemiBold,
                                )
                                StatusBadge(
                                    label = if (st.healthy) "Healthy" else "Attention",
                                    tone = if (st.healthy) BadgeTone.SUCCESS else BadgeTone.WARNING,
                                )
                            }
                            Spacer(Modifier.height(8.dp))
                            Text(
                                text = "Disk used: ${UploadPolicy.formatBytes(st.usedBytes)} / ${UploadPolicy.formatBytes(st.maxBytes)}",
                                style = MaterialTheme.typography.bodySmall,
                                fontWeight = FontWeight.Medium,
                            )
                            Spacer(Modifier.height(4.dp))
                            Text(
                                text = "Uploading to R2: ${st.pendingFiles} • Ready to flush: ${st.cleanupPendingFiles}" +
                                    (if (st.tempFiles > 0L) " • Temp: ${st.tempFiles}" else "") +
                                    (if (st.failedFiles > 0L) " • Failed: ${st.failedFiles}" else ""),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Spacer(Modifier.height(4.dp))
                            Text(
                                text = "Files move into local staging only after R2 verification and stay here until you flush manually.",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            if (!st.unhealthyReason.isNullOrBlank()) {
                                Spacer(Modifier.height(4.dp))
                                Text(
                                    text = st.unhealthyReason,
                                    style = MaterialTheme.typography.bodySmall,
                                    color = PhotoVaultTheme.extendedColors.warning,
                                )
                            }
                            Spacer(Modifier.height(12.dp))
                            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                                OutlinedButton(
                                    onClick = {
                                        verifyingStaging = true
                                        scope.launch {
                                            container.storageRepository.verifyStaging()
                                                .onSuccess { res ->
                                                    val msg = buildString {
                                                        append("Verified ${res.verifiedInR2}")
                                                        if (res.requeuedForR2 > 0) append(" • re-queued ${res.requeuedForR2} for R2")
                                                        if (res.orphansInR2 > 0) append(" • ${res.orphansInR2} orphan in R2")
                                                        if (res.orphansOnDisk > 0) append(" • ${res.orphansOnDisk} local-only")
                                                        if (res.missingLocal > 0) append(" • ${res.missingLocal} missing")
                                                        if (res.failedChecks > 0) append(" • ${res.failedChecks} failed")
                                                    }
                                                    snackbarHostState.showSnackbar(msg)
                                                }
                                                .onFailure { e ->
                                                    snackbarHostState.showSnackbar(e.message ?: "Failed to verify local staging.")
                                                }
                                            verifyingStaging = false
                                        }
                                    },
                                    enabled = !verifyingStaging && !flushingStaging,
                                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                                    modifier = Modifier.weight(1f),
                                ) {
                                    if (verifyingStaging) {
                                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                                        Spacer(Modifier.width(6.dp))
                                    }
                                    Text("Verify R2", maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis)
                                }
                                OutlinedButton(
                                    onClick = { confirmFlushStaging = true },
                                    enabled = !flushingStaging && !verifyingStaging,
                                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                                    modifier = Modifier.weight(1f),
                                ) {
                                    if (flushingStaging) {
                                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                                        Spacer(Modifier.width(6.dp))
                                    }
                                    Text("Flush staging", maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis)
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
                            Text("Browse R2 Folders")
                        }
                    }
                }
            }
        }
    }

    if (confirmFlushStaging) {
        ConfirmDeleteDialog(
            title = "Flush local staging?",
            message = "Removes orphaned inactive temp files (protecting pending R2 uploads) and deletes local staged copies that pass live R2 verification. Files not yet verified in R2 stay safely on disk.",
            confirmLabel = "Flush verified",
            onDismiss = { if (!flushingStaging) confirmFlushStaging = false },
            onConfirm = {
                confirmFlushStaging = false
                flushingStaging = true
                scope.launch {
                    container.storageRepository.flushStaging()
                        .onSuccess { res ->
                            val msg = buildString {
                                append("Removed ${res.removedFiles} verified (${UploadPolicy.formatBytes(res.freedBytes)})")
                                if (res.tempFilesRemoved > 0) append(" • ${res.tempFilesRemoved} temp")
                                if (res.skippedUnverifiedCount > 0) append(" • kept ${res.skippedUnverifiedCount} unverified")
                                if (res.failedCount > 0) append(" • ${res.failedCount} failed")
                            }
                            snackbarHostState.showSnackbar(msg)
                        }
                        .onFailure { e ->
                            snackbarHostState.showSnackbar(e.message ?: "Failed to flush local staging.")
                        }
                    flushingStaging = false
                }
            },
        )
    }
}

@Composable
private fun ProcessMemoryRow(
    name: String,
    rssText: String,
    deltaText: String,
    metaText: String,
    values: List<Long>,
    lineColor: Color,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(MaterialTheme.shapes.medium)
            .background(MaterialTheme.colorScheme.surfaceContainerHighest.copy(alpha = 0.45f))
            .padding(horizontal = 12.dp, vertical = 10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(name, style = MaterialTheme.typography.labelLarge, fontWeight = FontWeight.SemiBold)
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(rssText, style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
                Text(deltaText, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        Spacer(Modifier.height(2.dp))
        Text(metaText, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Spacer(Modifier.height(6.dp))
        SparklineCanvas(values = values, color = lineColor)
    }
}

@Composable
private fun SparklineCanvas(values: List<Long>, color: Color) {
    if (values.size < 2) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(22.dp)
                .clip(RoundedCornerShape(4.dp))
                .background(MaterialTheme.colorScheme.surfaceContainerHighest),
        )
        return
    }
    Canvas(
        modifier = Modifier
            .fillMaxWidth()
            .height(24.dp),
    ) {
        val min = values.minOrNull() ?: 0L
        val max = values.maxOrNull() ?: 0L
        val span = (max - min).coerceAtLeast(1L).toFloat()
        val path = Path()
        val padY = 2.dp.toPx()
        val usableH = (size.height - padY * 2f).coerceAtLeast(1f)
        values.forEachIndexed { idx, v ->
            val x = (idx.toFloat() / (values.size - 1).toFloat()) * size.width
            val y = size.height - padY - ((v - min).toFloat() / span) * usableH
            if (idx == 0) {
                path.moveTo(x, y)
            } else {
                path.lineTo(x, y)
            }
        }
        drawPath(
            path = path,
            color = color,
            style = Stroke(width = 2.dp.toPx(), cap = StrokeCap.Round),
        )
        val lastY = size.height - padY - ((values.last() - min).toFloat() / span) * usableH
        drawCircle(color = color, radius = 2.5.dp.toPx(), center = Offset(size.width, lastY))
    }
}

private fun formatSignedBytes(bytes: Long): String {
    if (bytes == 0L) return "0 B"
    val prefix = if (bytes > 0L) "+" else "-"
    return "$prefix${UploadPolicy.formatBytes(kotlin.math.abs(bytes))}"
}

private fun formatWindowLabel(seconds: Long): String = when {
    seconds <= 0L -> "live"
    seconds < 60L -> "${seconds}s"
    seconds < 3600L -> "${seconds / 60L}m"
    else -> String.format(java.util.Locale.US, "%.1fh", seconds / 3600.0)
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
