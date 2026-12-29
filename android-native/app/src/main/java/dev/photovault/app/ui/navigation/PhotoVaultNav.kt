package dev.photovault.app.ui.navigation

import androidx.compose.animation.animateColorAsState
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.Dashboard
import androidx.compose.material.icons.outlined.PhotoLibrary
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.rounded.CloudUpload
import androidx.compose.material.icons.rounded.Dashboard
import androidx.compose.material.icons.rounded.PhotoLibrary
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import dev.photovault.app.AppContainer
import dev.photovault.app.ui.dashboard.DashboardScreen
import dev.photovault.app.ui.gallerypicker.GalleryPickerScreen
import dev.photovault.app.ui.photos.PhotosScreen
import dev.photovault.app.ui.settings.SettingsScreen
import dev.photovault.app.ui.theme.BrandColors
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
                    color = BrandColors.Amber100,
                    contentColor = BrandColors.Amber700,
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
                    GalleryPickerScreen(
                        mediaRepository = container.deviceMediaRepository,
                        onBack = { navController.popBackStack() },
                        onConfirmSelection = { selected ->
                            scope.launch {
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
    Surface(
        color = MaterialTheme.colorScheme.surface,
        contentColor = MaterialTheme.colorScheme.onSurface,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.fillMaxWidth()) {
            HorizontalDivider(
                thickness = 0.5.dp,
                color = MaterialTheme.colorScheme.outlineVariant,
            )
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .windowInsetsPadding(
                        WindowInsets.navigationBars.union(
                            WindowInsets.displayCutout.only(WindowInsetsSides.Horizontal),
                        ),
                    )
                    .padding(horizontal = 4.dp, vertical = 6.dp)
                    .selectableGroup(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceEvenly,
            ) {
                AppTab.entries.forEach { tab ->
                    val selected = currentRoute == tab.route
                    val indicatorColor by animateColorAsState(
                        targetValue = if (selected) MaterialTheme.colorScheme.primaryContainer else Color.Transparent,
                        label = "tabIndicator",
                    )
                    val contentColor by animateColorAsState(
                        targetValue = if (selected) {
                            MaterialTheme.colorScheme.onPrimaryContainer
                        } else {
                            MaterialTheme.colorScheme.onSurfaceVariant
                        },
                        label = "tabContent",
                    )
                    Column(
                        modifier = Modifier
                            .weight(1f)
                            .clip(RoundedCornerShape(12.dp))
                            .selectable(
                                selected = selected,
                                onClick = { onSelectTab(tab) },
                                role = Role.Tab,
                            )
                            .padding(vertical = 4.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.Center,
                    ) {
                        Box(
                            modifier = Modifier
                                .width(60.dp)
                                .height(30.dp)
                                .clip(RoundedCornerShape(15.dp))
                                .background(indicatorColor),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(
                                imageVector = if (selected) tab.selectedIcon else tab.icon,
                                contentDescription = tab.label,
                                tint = contentColor,
                            )
                        }
                        Spacer(Modifier.height(4.dp))
                        Text(
                            text = tab.label,
                            style = MaterialTheme.typography.labelMedium,
                            fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                            color = if (selected) {
                                MaterialTheme.colorScheme.onSurface
                            } else {
                                MaterialTheme.colorScheme.onSurfaceVariant
                            },
                            maxLines = 1,
                            softWrap = false,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }
        }
    }
}
