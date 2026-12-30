package dev.photovault.app.ui.navigation

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.union
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.Dashboard
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.rounded.CloudUpload
import androidx.compose.material.icons.rounded.Dashboard
import androidx.compose.material.icons.rounded.PhotoLibrary
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarDefaults
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.foundation.layout.WindowInsets
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import dev.photovault.app.AppContainer
import dev.photovault.app.media.DeviceMediaRepository
import dev.photovault.app.ui.dashboard.DashboardScreen
import dev.photovault.app.ui.gallerypicker.GalleryPickerScreen
import dev.photovault.app.ui.photos.PhotosScreen
import dev.photovault.app.ui.settings.SettingsScreen
import dev.photovault.app.ui.theme.PhotoVaultTheme
import dev.photovault.app.ui.upload.UploadScreen
import dev.photovault.app.ui.uploadprogress.UploadProgressScreen
import kotlinx.coroutines.launch

enum class AppTab(
    val route: String,
    val label: String,
    val icon: ImageVector,
    val selectedIcon: ImageVector,
) {
    DASHBOARD("dashboard", "Dashboard", Icons.Outlined.Dashboard, Icons.Rounded.Dashboard),
    UPLOAD("upload", "Upload", Icons.Outlined.CloudUpload, Icons.Rounded.CloudUpload),
    PHOTOS("photos", "Photos", Icons.Outlined.PhotoLibrary, Icons.Rounded.PhotoLibrary),
    SETTINGS("settings", "Settings", Icons.Outlined.Settings, Icons.Rounded.Settings),
}

private const val ROUTE_GALLERY_PICKER = "gallery_picker"
private const val ROUTE_UPLOAD_PROGRESS = "upload_progress"

@Composable
fun AuthenticatedAppScaffold(
    container: AppContainer,
    username: String,
) {
    val navController = rememberNavController()
    val backStackEntry by navController.currentBackStackEntryAsState()
    val currentRoute = backStackEntry?.destination?.route
    val backendReachable by container.apiClient.backendReachable.collectAsState()
    val scope = rememberCoroutineScope()

    val showBottomBar = currentRoute != ROUTE_GALLERY_PICKER && currentRoute != ROUTE_UPLOAD_PROGRESS

    fun navigateToTab(tab: AppTab) {
        navController.navigate(tab.route) {
            popUpTo(navController.graph.findStartDestination().id) {
                saveState = true
            }
            launchSingleTop = true
            restoreState = true
        }
    }

    Scaffold(
        bottomBar = {
            if (showBottomBar) {
                PhotoVaultBottomBar(
                    currentRoute = currentRoute,
                    onSelectTab = ::navigateToTab,
                )
            }
        },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .consumeWindowInsets(padding),
        ) {
            if (!backendReachable) {
                Surface(
                    color = PhotoVaultTheme.extendedColors.warningContainer,
                    contentColor = PhotoVaultTheme.extendedColors.onWarningContainer,
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Text(
                        text = "Backend unreachable — check that your server is online and Tailscale is connected.",
                        style = MaterialTheme.typography.labelSmall,
                        modifier = Modifier.padding(horizontal = 16.dp, vertical = 6.dp),
                    )
                }
            }

            NavHost(
                navController = navController,
                startDestination = AppTab.DASHBOARD.route,
                modifier = Modifier.weight(1f),
            ) {
                composable(AppTab.DASHBOARD.route) {
                    DashboardScreen(
                        container = container,
                        username = username,
                        onGoToUpload = { navigateToTab(AppTab.UPLOAD) },
                        onGoToPhotos = { navigateToTab(AppTab.PHOTOS) },
                        onOpenUploadProgress = { navController.navigate(ROUTE_UPLOAD_PROGRESS) },
                    )
                }
                composable(AppTab.UPLOAD.route) {
                    UploadScreen(
                        container = container,
                        onOpenGalleryPicker = { navController.navigate(ROUTE_GALLERY_PICKER) },
                        onOpenUploadProgress = { navController.navigate(ROUTE_UPLOAD_PROGRESS) },
                    )
                }
                composable(ROUTE_UPLOAD_PROGRESS) {
                    UploadProgressScreen(
                        container = container,
                        onBack = { navController.popBackStack() },
                    )
                }
                composable(ROUTE_GALLERY_PICKER) {
                    val initialAlbumId = remember {
                        container.preferences.settings.value.lastGalleryAlbumId
                            .ifBlank { DeviceMediaRepository.ALL_ALBUMS_ID }
                    }
                    GalleryPickerScreen(
                        mediaRepository = container.deviceMediaRepository,
                        initialAlbumId = initialAlbumId,
                        onAlbumSelected = { albumId ->
                            scope.launch {
                                container.preferences.setLastGalleryAlbumId(albumId)
                            }
                        },
                        onBack = { navController.popBackStack() },
                        onConfirmSelection = { selected ->
                            scope.launch {
                                container.preferences.ensureLoaded()
                                val folder = container.preferences.settings.value.defaultUploadFolder
                                val meta = container.metaRepository.meta.value
                                container.uploadRepository.enqueueSelected(selected, folder, meta)
                                navController.popBackStack()
                            }
                        },
                    )
                }
                composable(AppTab.PHOTOS.route) {
                    PhotosScreen(container = container)
                }
                composable(AppTab.SETTINGS.route) {
                    SettingsScreen(container = container)
                }
            }
        }
    }
}

@Composable
private fun PhotoVaultBottomBar(
    currentRoute: String?,
    onSelectTab: (AppTab) -> Unit,
) {
    NavigationBar(
        windowInsets = NavigationBarDefaults.windowInsets.union(
            WindowInsets.displayCutout.only(WindowInsetsSides.Horizontal),
        ),
    ) {
        AppTab.entries.forEach { tab ->
            val selected = currentRoute == tab.route
            NavigationBarItem(
                selected = selected,
                onClick = { onSelectTab(tab) },
                icon = {
                    Icon(
                        imageVector = if (selected) tab.selectedIcon else tab.icon,
                        contentDescription = tab.label,
                    )
                },
                label = {
                    Text(
                        text = tab.label,
                        fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Ellipsis,
                    )
                },
                alwaysShowLabel = true,
            )
        }
    }
}
