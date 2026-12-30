package dev.photovault.app.ui.theme

import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.graphics.Color

object BrandColors {
    val Sky50 = Color(0xFFF0F9FF)
    val Sky100 = Color(0xFFE0F2FE)
    val Sky200 = Color(0xFFBAE6FD)
    val Sky400 = Color(0xFF38BDF8)
    val Sky500 = Color(0xFF0EA5E9)
    val Sky600 = Color(0xFF0284C7)
    val Sky700 = Color(0xFF0369A1)
    val Sky900 = Color(0xFF0C4A6E)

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

    val Emerald100 = Color(0xFFD1FAE5)
    val Emerald300 = Color(0xFF6EE7B7)
    val Emerald500 = Color(0xFF10B981)
    val Emerald700 = Color(0xFF047857)
    val Emerald950 = Color(0xFF064E3B)

    val Amber100 = Color(0xFFFEF3C7)
    val Amber300 = Color(0xFFFCD34D)
    val Amber500 = Color(0xFFF59E0B)
    val Amber700 = Color(0xFFB45309)
    val Amber950 = Color(0xFF78350F)

    val Rose100 = Color(0xFFFFE4E6)
    val Rose200 = Color(0xFFFECDD3)
    val Rose300 = Color(0xFFFDA4AF)
    val Rose400 = Color(0xFFFB7185)
    val Rose500 = Color(0xFFF43F5E)
    val Rose700 = Color(0xFFBE123C)
    val Rose950 = Color(0xFF881337)
}

internal val PhotoVaultLightColorScheme = lightColorScheme(
    primary = BrandColors.Sky600,
    onPrimary = Color.White,
    primaryContainer = BrandColors.Sky100,
    onPrimaryContainer = BrandColors.Sky900,
    secondary = BrandColors.Slate700,
    onSecondary = Color.White,
    secondaryContainer = BrandColors.Slate200,
    onSecondaryContainer = BrandColors.Slate900,
    tertiary = BrandColors.Emerald700,
    onTertiary = Color.White,
    tertiaryContainer = BrandColors.Emerald100,
    onTertiaryContainer = BrandColors.Emerald950,
    background = BrandColors.Slate50,
    onBackground = BrandColors.Slate900,
    surface = BrandColors.Slate50,
    onSurface = BrandColors.Slate900,
    surfaceVariant = BrandColors.Slate100,
    onSurfaceVariant = BrandColors.Slate600,
    surfaceDim = BrandColors.Slate200,
    surfaceBright = Color.White,
    surfaceContainerLowest = Color.White,
    surfaceContainerLow = Color.White,
    surfaceContainer = BrandColors.Slate100,
    surfaceContainerHigh = BrandColors.Slate200,
    surfaceContainerHighest = BrandColors.Slate300,
    outline = BrandColors.Slate400,
    outlineVariant = BrandColors.Slate200,
    inverseSurface = BrandColors.Slate800,
    inverseOnSurface = BrandColors.Slate50,
    inversePrimary = BrandColors.Sky400,
    scrim = Color.Black,
    error = BrandColors.Rose700,
    onError = Color.White,
    errorContainer = BrandColors.Rose100,
    onErrorContainer = BrandColors.Rose950,
)

internal val PhotoVaultDarkColorScheme = darkColorScheme(
    primary = BrandColors.Sky400,
    onPrimary = BrandColors.Slate950,
    primaryContainer = BrandColors.Sky900,
    onPrimaryContainer = BrandColors.Sky100,
    secondary = BrandColors.Slate300,
    onSecondary = BrandColors.Slate900,
    secondaryContainer = BrandColors.Slate800,
    onSecondaryContainer = BrandColors.Slate100,
    tertiary = BrandColors.Emerald300,
    onTertiary = BrandColors.Emerald950,
    tertiaryContainer = BrandColors.Emerald950,
    onTertiaryContainer = BrandColors.Emerald100,
    background = BrandColors.Slate950,
    onBackground = BrandColors.Slate100,
    surface = BrandColors.Slate950,
    onSurface = BrandColors.Slate100,
    surfaceVariant = BrandColors.Slate800,
    onSurfaceVariant = BrandColors.Slate400,
    surfaceDim = BrandColors.Slate950,
    surfaceBright = BrandColors.Slate800,
    surfaceContainerLowest = Color(0xFF01040E),
    surfaceContainerLow = BrandColors.Slate900,
    surfaceContainer = Color(0xFF131D31),
    surfaceContainerHigh = BrandColors.Slate800,
    surfaceContainerHighest = BrandColors.Slate700,
    outline = BrandColors.Slate600,
    outlineVariant = BrandColors.Slate800,
    inverseSurface = BrandColors.Slate100,
    inverseOnSurface = BrandColors.Slate900,
    inversePrimary = BrandColors.Sky600,
    scrim = Color.Black,
    error = BrandColors.Rose400,
    onError = BrandColors.Slate950,
    errorContainer = BrandColors.Rose950,
    onErrorContainer = BrandColors.Rose200,
)

/**
 * Semantic status colors aligned with Material 3 tonal container roles.
 * Provided via [LocalExtendedColors] so they respect the active in-app theme mode
 * even when it overrides the system dark/light setting.
 */
@Immutable
data class ExtendedColors(
    val success: Color,
    val onSuccess: Color,
    val successContainer: Color,
    val onSuccessContainer: Color,
    val warning: Color,
    val onWarning: Color,
    val warningContainer: Color,
    val onWarningContainer: Color,
    val info: Color,
    val onInfo: Color,
    val infoContainer: Color,
    val onInfoContainer: Color,
)

internal val LightExtendedColors = ExtendedColors(
    success = BrandColors.Emerald700,
    onSuccess = Color.White,
    successContainer = BrandColors.Emerald100,
    onSuccessContainer = BrandColors.Emerald700,
    warning = BrandColors.Amber700,
    onWarning = Color.White,
    warningContainer = BrandColors.Amber100,
    onWarningContainer = BrandColors.Amber700,
    info = BrandColors.Sky700,
    onInfo = Color.White,
    infoContainer = BrandColors.Sky100,
    onInfoContainer = BrandColors.Sky700,
)

internal val DarkExtendedColors = ExtendedColors(
    success = BrandColors.Emerald300,
    onSuccess = BrandColors.Emerald950,
    successContainer = BrandColors.Emerald950,
    onSuccessContainer = BrandColors.Emerald300,
    warning = BrandColors.Amber300,
    onWarning = BrandColors.Amber950,
    warningContainer = BrandColors.Amber950,
    onWarningContainer = BrandColors.Amber300,
    info = BrandColors.Sky400,
    onInfo = BrandColors.Sky900,
    infoContainer = BrandColors.Sky900,
    onInfoContainer = BrandColors.Sky200,
)

val LocalExtendedColors = staticCompositionLocalOf { LightExtendedColors }
