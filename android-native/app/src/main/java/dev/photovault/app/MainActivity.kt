package dev.photovault.app

import android.graphics.Color
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Surface
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.core.splashscreen.SplashScreen.Companion.installSplashScreen
import dev.photovault.app.data.AuthState
import dev.photovault.app.debug.ImmichDebugMonitorService
import dev.photovault.app.ui.login.LoginScreen
import dev.photovault.app.ui.navigation.AuthenticatedAppScaffold
import dev.photovault.app.ui.theme.PhotoVaultTheme
import dev.photovault.app.ui.theme.resolveDarkTheme

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        val splashScreen = installSplashScreen()
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()

        val container = (application as PhotoVaultApp).container
        splashScreen.setKeepOnScreenCondition {
            container.authRepository.state.value is AuthState.Loading
        }

        setContent {
            val settings by container.preferences.settings.collectAsState()
            val authState by container.authRepository.state.collectAsState()
            val useDark = resolveDarkTheme(settings.themeMode, isSystemInDarkTheme())

            DisposableEffect(useDark) {
                val barStyle = if (useDark) {
                    SystemBarStyle.dark(Color.TRANSPARENT)
                } else {
                    SystemBarStyle.light(Color.TRANSPARENT, Color.TRANSPARENT)
                }
                enableEdgeToEdge(
                    statusBarStyle = barStyle,
                    navigationBarStyle = barStyle,
                )
                onDispose {}
            }

            LaunchedEffect(Unit) {
                container.authRepository.bootstrap()
            }

            LaunchedEffect(authState, settings.debugModeEnabled) {
                if (authState is AuthState.Authenticated && settings.debugModeEnabled) {
                    ImmichDebugMonitorService.start(this@MainActivity)
                } else {
                    ImmichDebugMonitorService.stop(this@MainActivity)
                }
            }

            PhotoVaultTheme(
                themeMode = settings.themeMode,
                dynamicColor = settings.dynamicColor,
            ) {
                when (val state = authState) {
                    AuthState.Loading -> {
                        Surface(modifier = Modifier.fillMaxSize()) {
                            Box(contentAlignment = Alignment.Center) {
                                CircularProgressIndicator()
                            }
                        }
                    }

                    AuthState.Unauthenticated -> {
                        LoginScreen(
                            initialServerUrl = settings.serverBaseUrl,
                            apiClient = container.apiClient,
                            authRepository = container.authRepository,
                        )
                    }

                    is AuthState.Authenticated -> {
                        AuthenticatedAppScaffold(
                            container = container,
                            username = state.username,
                        )
                    }
                }
            }
        }
    }
}
