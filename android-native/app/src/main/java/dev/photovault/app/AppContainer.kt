package dev.photovault.app

import android.content.Context
import dev.photovault.app.core.db.PhotoVaultDatabase
import dev.photovault.app.core.network.AuthTokenProvider
import dev.photovault.app.core.network.PhotoVaultApiClient
import dev.photovault.app.core.storage.SessionPreferences
import dev.photovault.app.data.AuthRepository
import dev.photovault.app.data.GallerySyncRepository
import dev.photovault.app.data.MetaRepository
import dev.photovault.app.data.PhotosRepository
import dev.photovault.app.data.StorageRepository
import dev.photovault.app.data.UploadRepository
import dev.photovault.app.media.DeviceMediaRepository
import dev.photovault.app.work.UploadScheduler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch

/**
 * Lightweight manual dependency container keeping build times fast and footprint small.
 */
class AppContainer(context: Context) {
    private val appContext = context.applicationContext
    private val appScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    val preferences = SessionPreferences(appContext)
    val database = PhotoVaultDatabase.create(appContext)

    lateinit var authRepository: AuthRepository
        private set

    val apiClient = PhotoVaultApiClient(
        authProvider = object : AuthTokenProvider {
            override fun sessionToken(): String? = preferences.session.value.sessionToken
            override fun csrfToken(): String? = preferences.session.value.csrfToken
            override fun baseUrl(): String = preferences.settings.value.serverBaseUrl
            override fun onUnauthorized() {
                if (::authRepository.isInitialized) {
                    appScope.launch { authRepository.handleUnauthorized() }
                }
            }
        },
        debugLogging = BuildConfig.DEBUG,
    )

    init {
        authRepository = AuthRepository(apiClient, preferences)
    }

    val metaRepository = MetaRepository(apiClient)
    val storageRepository = StorageRepository(apiClient)
    val gallerySyncRepository = GallerySyncRepository(apiClient)
    val photosRepository = PhotosRepository(apiClient, preferences)
    val uploadRepository = UploadRepository(database.uploadQueueDao(), preferences)
    val deviceMediaRepository = DeviceMediaRepository(appContext)
    val uploadScheduler = UploadScheduler(appContext)
}
