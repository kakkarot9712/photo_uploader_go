package dev.photovault.app.data

import dev.photovault.app.core.network.ApiException
import dev.photovault.app.core.network.PhotoVaultApiClient
import dev.photovault.app.core.storage.SessionPreferences
import dev.photovault.app.core.model.UploadPolicy
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

sealed interface AuthState {
    data object Loading : AuthState
    data object Unauthenticated : AuthState
    data class Authenticated(val username: String) : AuthState
}

class AuthRepository(
    private val apiClient: PhotoVaultApiClient,
    private val preferences: SessionPreferences,
) {
    private val _state = MutableStateFlow<AuthState>(AuthState.Loading)
    val state: StateFlow<AuthState> = _state.asStateFlow()

    suspend fun bootstrap() {
        preferences.ensureLoaded()
        val stored = preferences.session.value
        val baseUrl = preferences.settings.value.serverBaseUrl
        if (!stored.hasToken || baseUrl.isBlank()) {
            _state.value = AuthState.Unauthenticated
            return
        }

        try {
            val session = apiClient.getSession()
            if (session.authenticated) {
                val resolvedUser = session.username.ifBlank { stored.username.ifBlank { "admin" } }
                preferences.saveSession(
                    sessionToken = session.sessionToken,
                    csrfToken = session.csrfToken,
                    username = resolvedUser,
                    expiresAt = session.expiresAt,
                )
                _state.value = AuthState.Authenticated(resolvedUser)
            } else {
                preferences.clearSession()
                _state.value = AuthState.Unauthenticated
            }
        } catch (e: ApiException) {
            when {
                e.isUnauthorized -> {
                    preferences.clearSession()
                    _state.value = AuthState.Unauthenticated
                }

                e.isNetworkError -> {
                    // Allow opening the app offline when a token is already stored;
                    // the unreachable banner will surface connectivity status.
                    _state.value = AuthState.Authenticated(stored.username.ifBlank { "admin" })
                }

                else -> {
                    _state.value = AuthState.Unauthenticated
                }
            }
        } catch (_: Exception) {
            _state.value = AuthState.Unauthenticated
        }
    }

    suspend fun login(
        rawServerUrl: String,
        username: String,
        password: String,
    ): Result<Unit> = runCatching {
        val normalizedUrl = UploadPolicy.normalizeBaseUrl(rawServerUrl)
        if (normalizedUrl.isEmpty()) {
            throw IllegalArgumentException("Please enter a valid http(s) server URL.")
        }
        val cleanUser = username.trim()
        if (cleanUser.isEmpty() || password.isEmpty()) {
            throw IllegalArgumentException("Username and password are required.")
        }

        val session = apiClient.login(
            username = cleanUser,
            password = password,
            baseUrlOverride = normalizedUrl,
        )
        val resolvedUser = session.username.ifBlank { cleanUser }
        preferences.setServerBaseUrl(normalizedUrl)
        preferences.saveSession(
            sessionToken = session.sessionToken,
            csrfToken = session.csrfToken,
            username = resolvedUser,
            expiresAt = session.expiresAt,
        )
        _state.value = AuthState.Authenticated(resolvedUser)
    }

    suspend fun logout() {
        runCatching { apiClient.logout() }
        preferences.clearSession()
        _state.value = AuthState.Unauthenticated
    }

    suspend fun handleUnauthorized() {
        preferences.clearSession()
        _state.value = AuthState.Unauthenticated
    }
}
