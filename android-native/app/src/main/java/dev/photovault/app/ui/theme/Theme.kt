package dev.photovault.app.ui.theme

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import dev.photovault.app.core.model.ThemeMode

object BrandColors {
    val Sky50 = Color(0xFFF0F9FF)
    val Sky100 = Color(0xFFE0F2FE)
    val Sky400 = Color(0xFF38BDF8)
    val Sky500 = Color(0xFF0EA5E9)
    val Sky600 = Color(0xFF0284C7)
    val Sky700 = Color(0xFF0369A1)

    val Slate50 = Color(0xFFF8FAFC)
    val Slate100 = Color(0xFFF1F5F9)
    val Slate200 = Color(0xFFE2E8F0)
    val Slate300 = Color(0xFFCBD5E1)
    val Slate400 = Color(0xFF94A3B8)
    val Slate500 = Color(0xFF64748B)
    val Slate600 = Color(0xFF475569)
    val Slate700 = Color(0xFF334155)
    val Slate800 = Color(0xFF1E293B)
    val Slate900 = Color(0xFF0F172A)
    val Slate950 = Color(0xFF020617)

    val Emerald500 = Color(0xFF10B981)
    val Emerald700 = Color(0xFF047857)
    val Emerald100 = Color(0xFFD1FAE5)
    val Emerald950 = Color(0xFF064E3B)

    val Amber500 = Color(0xFFF59E0B)
    val Amber700 = Color(0xFFB45309)
    val Amber100 = Color(0xFFFEF3C7)
    val Amber950 = Color(0xFF78350F)

    val Rose500 = Color(0xFFF43F5E)
    val Rose700 = Color(0xFFBE123C)
    val Rose100 = Color(0xFFFFE4E6)
    val Rose950 = Color(0xFF881337)
}

private val LightColors = lightColorScheme(
    primary = BrandColors.Sky600,
    onPrimary = Color.White,
    primaryContainer = BrandColors.Sky100,
    onPrimaryContainer = BrandColors.Sky700,
    secondary = BrandColors.Slate700,
    onSecondary = Color.White,
    secondaryContainer = BrandColors.Slate200,
    onSecondaryContainer = BrandColors.Slate900,
    tertiary = BrandColors.Emerald700,
    onTertiary = Color.White,
    background = BrandColors.Slate50,
    onBackground = BrandColors.Slate900,
    surface = Color.White,
    onSurface = BrandColors.Slate900,
    surfaceVariant = BrandColors.Slate100,
    onSurfaceVariant = BrandColors.Slate600,
    surfaceContainerLowest = Color.White,
    surfaceContainerLow = BrandColors.Slate50,
    surfaceContainer = BrandColors.Slate100,
    surfaceContainerHigh = BrandColors.Slate200,
    surfaceContainerHighest = BrandColors.Slate300,
    outline = BrandColors.Slate300,
    outlineVariant = BrandColors.Slate200,
    error = BrandColors.Rose700,
    onError = Color.White,
    errorContainer = BrandColors.Rose100,
    onErrorContainer = BrandColors.Rose700,
)

private val DarkColors = darkColorScheme(
    primary = BrandColors.Sky400,
    onPrimary = BrandColors.Slate950,
    primaryContainer = Color(0xFF0C4A6E),
    onPrimaryContainer = BrandColors.Sky100,
    secondary = BrandColors.Slate300,
    onSecondary = BrandColors.Slate900,
    secondaryContainer = BrandColors.Slate800,
    onSecondaryContainer = BrandColors.Slate100,
    tertiary = BrandColors.Emerald500,
    onTertiary = BrandColors.Slate950,
    background = BrandColors.Slate950,
    onBackground = BrandColors.Slate100,
    surface = BrandColors.Slate900,
    onSurface = BrandColors.Slate100,
    surfaceVariant = BrandColors.Slate800,
    onSurfaceVariant = BrandColors.Slate400,
    surfaceContainerLowest = BrandColors.Slate950,
    surfaceContainerLow = BrandColors.Slate900,
    surfaceContainer = Color(0xFF131D31),
    surfaceContainerHigh = BrandColors.Slate800,
    surfaceContainerHighest = BrandColors.Slate700,
    outline = BrandColors.Slate700,
    outlineVariant = BrandColors.Slate800,
    error = Color(0xFFFB7185),
    onError = BrandColors.Slate950,
    errorContainer = BrandColors.Rose950,
    onErrorContainer = Color(0xFFFECDD3),
)

@Composable
fun PhotoVaultTheme(
    themeMode: ThemeMode = ThemeMode.SYSTEM,
    content: @Composable () -> Unit,
) {
    val useDark = when (themeMode) {
        ThemeMode.SYSTEM -> isSystemInDarkTheme()
        ThemeMode.LIGHT -> false
        ThemeMode.DARK -> true
    }

    MaterialTheme(
        colorScheme = if (useDark) DarkColors else LightColors,
        content = content,
    )
}
