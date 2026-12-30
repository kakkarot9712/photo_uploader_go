package dev.photovault.app.core.storage

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import dev.photovault.app.core.model.ThemeMode
import dev.photovault.app.core.model.UploadPolicy
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch

private val Context.photoVaultDataStore: DataStore<Preferences> by preferencesDataStore(
    name = "photo_vault_prefs",
)

data class StoredSession(
    val sessionToken: String? = null,
    val csrfToken: String? = null,
    val username: String = "",
    val expiresAt: String = "",
) {
    val hasToken: Boolean get() = !sessionToken.isNullOrBlank()
}

data class AppSettings(
    val serverBaseUrl: String = "",
    val immichUrlOverride: String = "",
    val uploadConcurrency: Int = 4,
    val themeMode: ThemeMode = ThemeMode.SYSTEM,
    val dynamicColor: Boolean = true,
    val defaultUploadFolder: String = "",
)

/**
 * Stores encrypted session credentials (via Android Keystore AES-GCM) and user settings
 * in Jetpack DataStore Preferences.
 */
class SessionPreferences(private val context: Context) {
    private object Keys {
        val ENC_SESSION_TOKEN = stringPreferencesKey("enc_session_token")
        val ENC_CSRF_TOKEN = stringPreferencesKey("enc_csrf_token")
        val USERNAME = stringPreferencesKey("username")
        val EXPIRES_AT = stringPreferencesKey("expires_at")
        val SERVER_BASE_URL = stringPreferencesKey("server_base_url")
        val IMMICH_URL_OVERRIDE = stringPreferencesKey("immich_url_override")
        val UPLOAD_CONCURRENCY = intPreferencesKey("upload_concurrency")
        val THEME_MODE = stringPreferencesKey("theme_mode")
        val DYNAMIC_COLOR = booleanPreferencesKey("dynamic_color")
        val DEFAULT_UPLOAD_FOLDER = stringPreferencesKey("default_upload_folder")
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    private val _session = MutableStateFlow(StoredSession())
    val session: StateFlow<StoredSession> = _session.asStateFlow()

    private val _settings = MutableStateFlow(AppSettings())
    val settings: StateFlow<AppSettings> = _settings.asStateFlow()

    private val _initialized = MutableStateFlow(false)
    val initialized: StateFlow<Boolean> = _initialized.asStateFlow()

    val themeModeFlow: Flow<ThemeMode> = settings.map { it.themeMode }

    init {
        scope.launch {
            context.photoVaultDataStore.data.collect { prefs ->
                _session.value = decodeSession(prefs)
                _settings.value = decodeSettings(prefs)
                if (!_initialized.value) {
                    _initialized.value = true
                }
            }
        }
    }

    suspend fun ensureLoaded() {
        if (_initialized.value) return
        val prefs = context.photoVaultDataStore.data.first()
        _session.value = decodeSession(prefs)
        _settings.value = decodeSettings(prefs)
        _initialized.value = true
    }

    suspend fun saveSession(
        sessionToken: String?,
        csrfToken: String?,
        username: String,
        expiresAt: String,
    ) {
        val updated = StoredSession(
            sessionToken = sessionToken ?: _session.value.sessionToken,
            csrfToken = csrfToken,
            username = username,
            expiresAt = expiresAt,
        )
        _session.value = updated
        context.photoVaultDataStore.edit { prefs ->
            updated.sessionToken?.let {
                prefs[Keys.ENC_SESSION_TOKEN] = KeystoreCrypto.encrypt(it)
            }
            if (!csrfToken.isNullOrBlank()) {
                prefs[Keys.ENC_CSRF_TOKEN] = KeystoreCrypto.encrypt(csrfToken)
            } else {
                prefs.remove(Keys.ENC_CSRF_TOKEN)
            }
            prefs[Keys.USERNAME] = username
            prefs[Keys.EXPIRES_AT] = expiresAt
        }
    }

    suspend fun clearSession() {
        _session.value = StoredSession()
        context.photoVaultDataStore.edit { prefs ->
            prefs.remove(Keys.ENC_SESSION_TOKEN)
            prefs.remove(Keys.ENC_CSRF_TOKEN)
            prefs.remove(Keys.USERNAME)
            prefs.remove(Keys.EXPIRES_AT)
        }
    }

    suspend fun setServerBaseUrl(rawUrl: String) {
        val normalized = UploadPolicy.normalizeBaseUrl(rawUrl)
        _settings.value = _settings.value.copy(serverBaseUrl = normalized)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.SERVER_BASE_URL] = normalized
        }
    }

    suspend fun setImmichUrlOverride(rawUrl: String) {
        val sanitized = UploadPolicy.sanitizeDisplayUrl(rawUrl)
        _settings.value = _settings.value.copy(immichUrlOverride = sanitized)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.IMMICH_URL_OVERRIDE] = sanitized
        }
    }

    suspend fun setUploadConcurrency(concurrency: Int) {
        val clamped = concurrency.coerceIn(1, 8)
        _settings.value = _settings.value.copy(uploadConcurrency = clamped)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.UPLOAD_CONCURRENCY] = clamped
        }
    }

    suspend fun setThemeMode(mode: ThemeMode) {
        _settings.value = _settings.value.copy(themeMode = mode)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.THEME_MODE] = mode.name
        }
    }

    suspend fun setDynamicColor(enabled: Boolean) {
        _settings.value = _settings.value.copy(dynamicColor = enabled)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.DYNAMIC_COLOR] = enabled
        }
    }

    suspend fun setDefaultUploadFolder(folder: String) {
        val normalized = UploadPolicy.normalizeFolderPrefix(folder).getOrDefault("")
        _settings.value = _settings.value.copy(defaultUploadFolder = normalized)
        context.photoVaultDataStore.edit { prefs ->
            prefs[Keys.DEFAULT_UPLOAD_FOLDER] = normalized
        }
    }

    private fun decodeSession(prefs: Preferences): StoredSession {
        val encToken = prefs[Keys.ENC_SESSION_TOKEN]
        val encCsrf = prefs[Keys.ENC_CSRF_TOKEN]
        val token = encToken?.let { KeystoreCrypto.decrypt(it) }
        val csrf = encCsrf?.let { KeystoreCrypto.decrypt(it) }
        return StoredSession(
            sessionToken = token,
            csrfToken = csrf,
            username = prefs[Keys.USERNAME].orEmpty(),
            expiresAt = prefs[Keys.EXPIRES_AT].orEmpty(),
        )
    }

    private fun decodeSettings(prefs: Preferences): AppSettings {
        val themeName = prefs[Keys.THEME_MODE]
        val theme = ThemeMode.entries.firstOrNull { it.name == themeName } ?: ThemeMode.SYSTEM
        return AppSettings(
            serverBaseUrl = prefs[Keys.SERVER_BASE_URL].orEmpty(),
            immichUrlOverride = prefs[Keys.IMMICH_URL_OVERRIDE].orEmpty(),
            uploadConcurrency = (prefs[Keys.UPLOAD_CONCURRENCY] ?: 4).coerceIn(1, 8),
            themeMode = theme,
            dynamicColor = prefs[Keys.DYNAMIC_COLOR] ?: true,
            defaultUploadFolder = prefs[Keys.DEFAULT_UPLOAD_FOLDER].orEmpty(),
        )
    }
}
