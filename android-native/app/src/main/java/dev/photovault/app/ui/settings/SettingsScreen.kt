package dev.photovault.app.ui.settings

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.ContextCompat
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
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.Logout
import androidx.compose.material.icons.outlined.CleaningServices
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Slider
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import coil3.SingletonImageLoader
import coil3.annotation.ExperimentalCoilApi
import dev.photovault.app.AppContainer
import dev.photovault.app.BuildConfig
import dev.photovault.app.core.model.ThemeMode
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.debug.ImmichDebugMonitorService
import dev.photovault.app.ui.theme.supportsDynamicColor
import kotlinx.coroutines.launch
import kotlin.math.roundToInt

@OptIn(ExperimentalMaterial3Api::class, ExperimentalCoilApi::class)
@Composable
fun SettingsScreen(
    container: AppContainer,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }

    val settings by container.preferences.settings.collectAsState()
    val meta by container.metaRepository.meta.collectAsState()

    var backendUrl by remember(settings.serverBaseUrl) { mutableStateOf(settings.serverBaseUrl) }
    var immichUrl by remember(settings.immichUrlOverride) { mutableStateOf(settings.immichUrlOverride) }
    var concurrencySlider by remember(settings.uploadConcurrency) {
        mutableFloatStateOf(settings.uploadConcurrency.toFloat())
    }
    val notifPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (granted) {
            scope.launch {
                container.preferences.setDebugModeEnabled(true)
                ImmichDebugMonitorService.start(context)
                snackbarHostState.showSnackbar("Debug mode enabled.")
            }
        } else {
            scope.launch {
                snackbarHostState.showSnackbar("Notification permission is required for debug alerts.")
            }
        }
    }

    val scrollBehavior = TopAppBarDefaults.pinnedScrollBehavior()

    Scaffold(
        modifier = Modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = { Text("Settings", fontWeight = FontWeight.Bold) },
                scrollBehavior = scrollBehavior,
            )
        },
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { padding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            // Server Configuration
            item {
                SettingsCard(title = "Server & Immich") {
                    OutlinedTextField(
                        value = backendUrl,
                        onValueChange = { backendUrl = it },
                        label = { Text("Backend URL", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        placeholder = { Text("http://100.x.y.z:8080", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        singleLine = true,
                        shape = MaterialTheme.shapes.medium,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Spacer(Modifier.height(10.dp))
                    OutlinedTextField(
                        value = immichUrl,
                        onValueChange = { immichUrl = it },
                        label = { Text("Immich URL (optional override)", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        placeholder = { Text(meta?.immichPublicUrl ?: "https://immich.example.com", maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        singleLine = true,
                        shape = MaterialTheme.shapes.medium,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Spacer(Modifier.height(12.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        Button(
                            onClick = {
                                val norm = UploadPolicy.normalizeBaseUrl(backendUrl)
                                if (norm.isEmpty()) {
                                    scope.launch { snackbarHostState.showSnackbar("Enter a valid server URL.") }
                                    return@Button
                                }
                                scope.launch {
                                    val previousUrl = container.preferences.settings.value.serverBaseUrl
                                    container.preferences.setServerBaseUrl(norm)
                                    container.preferences.setImmichUrlOverride(immichUrl)
                                    if (previousUrl.isNotBlank() && previousUrl != norm) {
                                        container.photosRepository.clearCache()
                                    }
                                    snackbarHostState.showSnackbar("Server settings saved.")
                                }
                            },
                            modifier = Modifier.weight(1f),
                        ) {
                            Text("Save URLs")
                        }
                        OutlinedButton(
                            onClick = {
                                scope.launch {
                                    val norm = UploadPolicy.normalizeBaseUrl(backendUrl)
                                    runCatching { container.apiClient.readyz(baseUrlOverride = norm) }
                                        .onSuccess { resp ->
                                            snackbarHostState.showSnackbar("Ready check: ${resp.status}")
                                        }
                                        .onFailure { err ->
                                            snackbarHostState.showSnackbar(err.message ?: "Unreachable")
                                        }
                                }
                            },
                        ) {
                            Text("Test")
                        }
                    }
                }
            }

            // Upload Performance
            item {
                SettingsCard(title = "Upload Performance") {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text("Concurrent uploads", style = MaterialTheme.typography.bodyMedium)
                        Text(
                            "${concurrencySlider.roundToInt()}",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.Bold,
                            color = MaterialTheme.colorScheme.primary,
                        )
                    }
                    Slider(
                        value = concurrencySlider,
                        onValueChange = { concurrencySlider = it },
                        onValueChangeFinished = {
                            val value = concurrencySlider.roundToInt().coerceIn(1, 8)
                            scope.launch { container.preferences.setUploadConcurrency(value) }
                        },
                        valueRange = 1f..8f,
                        steps = 6,
                    )
                    Text(
                        "Streams original photos directly to R2 with WorkManager background support and zero re-encoding.",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }

            // Appearance
            item {
                SettingsCard(title = "Appearance") {
                    SingleChoiceSegmentedButtonRow(
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        val modes = ThemeMode.entries
                        modes.forEachIndexed { index, mode ->
                            val label = when (mode) {
                                ThemeMode.SYSTEM -> "System"
                                ThemeMode.LIGHT -> "Light"
                                ThemeMode.DARK -> "Dark"
                            }
                            SegmentedButton(
                                selected = settings.themeMode == mode,
                                onClick = { scope.launch { container.preferences.setThemeMode(mode) } },
                                shape = SegmentedButtonDefaults.itemShape(
                                    index = index,
                                    count = modes.size,
                                ),
                                label = { Text(label, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                            )
                        }
                    }

                    if (supportsDynamicColor()) {
                        Spacer(Modifier.height(14.dp))
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = "Dynamic color",
                                    style = MaterialTheme.typography.bodyMedium,
                                    fontWeight = FontWeight.Medium,
                                )
                                Text(
                                    text = "Match app colors to your Material You wallpaper palette.",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            Switch(
                                checked = settings.dynamicColor,
                                onCheckedChange = { enabled ->
                                    scope.launch { container.preferences.setDynamicColor(enabled) }
                                },
                            )
                        }
                    }
                }
            }

            // Debug Mode
            item {
                SettingsCard(title = "Debug Mode") {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = "Immich event notifications",
                                style = MaterialTheme.typography.bodyMedium,
                                fontWeight = FontWeight.Medium,
                            )
                            Text(
                                text = "Notify on each library scan and thumbnail generation start/completion.",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        Switch(
                            checked = settings.debugModeEnabled,
                            onCheckedChange = { enabled ->
                                if (enabled) {
                                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
                                        ContextCompat.checkSelfPermission(
                                            context,
                                            Manifest.permission.POST_NOTIFICATIONS,
                                        ) != PackageManager.PERMISSION_GRANTED
                                    ) {
                                        notifPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
                                        return@Switch
                                    }
                                    scope.launch {
                                        container.preferences.setDebugModeEnabled(true)
                                        ImmichDebugMonitorService.start(context)
                                        snackbarHostState.showSnackbar("Debug mode enabled.")
                                    }
                                } else {
                                    scope.launch {
                                        container.preferences.setDebugModeEnabled(false)
                                        ImmichDebugMonitorService.stop(context)
                                        snackbarHostState.showSnackbar("Debug mode disabled.")
                                    }
                                }
                            },
                        )
                    }
                }
            }

            // Cache & About
            item {
                SettingsCard(title = "Storage & About") {
                    OutlinedButton(
                        onClick = {
                            val loader = SingletonImageLoader.get(context)
                            loader.memoryCache?.clear()
                            loader.diskCache?.clear()
                            scope.launch { snackbarHostState.showSnackbar("Thumbnail cache cleared.") }
                        },
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Icon(Icons.Outlined.CleaningServices, contentDescription = null, modifier = Modifier.size(18.dp))
                        Spacer(Modifier.width(8.dp))
                        Text("Clear thumbnail cache")
                    }
                    Spacer(Modifier.height(10.dp))
                    Text(
                        "App version: ${BuildConfig.VERSION_NAME} • Server: ${meta?.version ?: "unknown"}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }

            // Sign Out
            item {
                Button(
                    onClick = {
                        scope.launch {
                            ImmichDebugMonitorService.stop(context)
                            container.uploadScheduler.cancelAll()
                            container.metaRepository.clear()
                            container.storageRepository.clear()
                            container.gallerySyncRepository.clear()
                            container.photosRepository.clearCache()
                            container.authRepository.logout()
                        }
                    },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = MaterialTheme.colorScheme.errorContainer,
                        contentColor = MaterialTheme.colorScheme.onErrorContainer,
                    ),
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(50.dp),
                    shape = MaterialTheme.shapes.medium,
                ) {
                    Icon(Icons.AutoMirrored.Outlined.Logout, contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.width(8.dp))
                    Text("Sign out", fontWeight = FontWeight.SemiBold)
                }
            }
        }
    }
}

@Composable
private fun SettingsCard(
    title: String,
    content: @Composable () -> Unit,
) {
    Card(
        modifier = Modifier.fillMaxWidth(),
        shape = MaterialTheme.shapes.large,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
    ) {
        Column(modifier = Modifier.padding(16.dp)) {
            Text(
                text = title,
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.SemiBold,
            )
            Spacer(Modifier.height(12.dp))
            content()
        }
    }
}
