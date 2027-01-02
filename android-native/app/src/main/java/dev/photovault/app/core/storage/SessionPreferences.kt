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
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.concurrent.atomic.AtomicInteger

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
    val lastGalleryAlbumId: String = "",
    val debugModeEnabled: Boolean = false,
)

@Serializable
data class FolderCacheState(
    val folders: Set<String> = emptySet(),
    val syncedParents: Set<String> = emptySet(),
    val localCreatedFolders: Set<String> = emptySet(),
    val lastSyncedAtMs: Long = 0L,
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
        val LAST_GALLERY_ALBUM_ID = stringPreferencesKey("last_gallery_album_id")
        val FOLDER_CACHE_JSON = stringPreferencesKey("folder_cache_json")
        val DEBUG_MODE_ENABLED = booleanPreferencesKey("debug_mode_enabled")
    }

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val pendingSettingsEdits = AtomicInteger(0)

    private val _session = MutableStateFlow(StoredSession())
    val session: StateFlow<StoredSession> = _session.asStateFlow()

    private val _settings = MutableStateFlow(AppSettings())
    val settings: StateFlow<AppSettings> = _settings.asStateFlow()

    private val _folderCache = MutableStateFlow(FolderCacheState())
    val folderCache: StateFlow<FolderCacheState> = _folderCache.asStateFlow()

    private val _initialized = MutableStateFlow(false)
    val initialized: StateFlow<Boolean> = _initialized.asStateFlow()

    val themeModeFlow: Flow<ThemeMode> = settings.map { it.themeMode }

    init {
        scope.launch {
            context.photoVaultDataStore.data.collect { prefs ->
                _session.value = decodeSession(prefs)
                if (pendingSettingsEdits.get() == 0) {
                    _settings.value = decodeSettings(prefs)
                }
                _folderCache.value = decodeFolderCache(prefs)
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
        if (pendingSettingsEdits.get() == 0) {
            _settings.value = decodeSettings(prefs)
        }
        _folderCache.value = decodeFolderCache(prefs)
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

    private suspend fun updateSettings(
        optimisticUpdate: (AppSettings) -> AppSettings,
        persist: (androidx.datastore.preferences.core.MutablePreferences) -> Unit,
    ) {
        pendingSettingsEdits.incrementAndGet()
        _settings.value = optimisticUpdate(_settings.value)
        try {
            val committed = withContext(NonCancellable) {
                context.photoVaultDataStore.edit(persist)
            }
            if (pendingSettingsEdits.decrementAndGet() == 0) {
                _settings.value = decodeSettings(committed)
            }
        } catch (e: Throwable) {
            pendingSettingsEdits.decrementAndGet()
            throw e
        }
    }

    suspend fun setServerBaseUrl(rawUrl: String) {
        val normalized = UploadPolicy.normalizeBaseUrl(rawUrl)
        updateSettings(
            optimisticUpdate = { it.copy(serverBaseUrl = normalized) },
            persist = { prefs -> prefs[Keys.SERVER_BASE_URL] = normalized },
        )
    }

    suspend fun setImmichUrlOverride(rawUrl: String) {
        val sanitized = UploadPolicy.sanitizeDisplayUrl(rawUrl)
        updateSettings(
            optimisticUpdate = { it.copy(immichUrlOverride = sanitized) },
            persist = { prefs -> prefs[Keys.IMMICH_URL_OVERRIDE] = sanitized },
        )
    }

    suspend fun setUploadConcurrency(concurrency: Int) {
        val clamped = concurrency.coerceIn(1, 8)
        updateSettings(
            optimisticUpdate = { it.copy(uploadConcurrency = clamped) },
            persist = { prefs -> prefs[Keys.UPLOAD_CONCURRENCY] = clamped },
        )
    }

    suspend fun setThemeMode(mode: ThemeMode) {
        updateSettings(
            optimisticUpdate = { it.copy(themeMode = mode) },
            persist = { prefs -> prefs[Keys.THEME_MODE] = mode.name },
        )
    }

    suspend fun setDynamicColor(enabled: Boolean) {
        updateSettings(
            optimisticUpdate = { it.copy(dynamicColor = enabled) },
            persist = { prefs -> prefs[Keys.DYNAMIC_COLOR] = enabled },
        )
    }

    suspend fun setDefaultUploadFolder(folder: String) {
        val normalized = UploadPolicy.normalizeFolderPrefix(folder).getOrDefault("")
        updateSettings(
            optimisticUpdate = { it.copy(defaultUploadFolder = normalized) },
            persist = { prefs -> prefs[Keys.DEFAULT_UPLOAD_FOLDER] = normalized },
        )
    }

    suspend fun setLastGalleryAlbumId(albumId: String) {
        val cleaned = albumId.trim()
        updateSettings(
            optimisticUpdate = { it.copy(lastGalleryAlbumId = cleaned) },
            persist = { prefs -> prefs[Keys.LAST_GALLERY_ALBUM_ID] = cleaned },
        )
    }

    suspend fun setDebugModeEnabled(enabled: Boolean) {
        updateSettings(
            optimisticUpdate = { it.copy(debugModeEnabled = enabled) },
            persist = { prefs -> prefs[Keys.DEBUG_MODE_ENABLED] = enabled },
        )
    }

    suspend fun setFolderCache(state: FolderCacheState) {
        _folderCache.value = state
        val encoded = json.encodeToString(FolderCacheState.serializer(), state)
        withContext(NonCancellable) {
            context.photoVaultDataStore.edit { prefs ->
                prefs[Keys.FOLDER_CACHE_JSON] = encoded
            }
        }
    }

    suspend fun clearFolderCache() {
        _folderCache.value = FolderCacheState()
        withContext(NonCancellable) {
            context.photoVaultDataStore.edit { prefs ->
                prefs.remove(Keys.FOLDER_CACHE_JSON)
            }
        }
    }

    private fun decodeFolderCache(prefs: Preferences): FolderCacheState {
        val raw = prefs[Keys.FOLDER_CACHE_JSON].orEmpty()
        if (raw.isBlank()) return FolderCacheState()
        return runCatching {
            json.decodeFromString(FolderCacheState.serializer(), raw)
        }.getOrDefault(FolderCacheState())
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
            lastGalleryAlbumId = prefs[Keys.LAST_GALLERY_ALBUM_ID].orEmpty(),
            debugModeEnabled = prefs[Keys.DEBUG_MODE_ENABLED] ?: false,
        )
    }
}
