package dev.photovault.app.core.network

import dev.photovault.app.core.model.ApiErrorEnvelope
import dev.photovault.app.core.model.AppMetaResponse
import dev.photovault.app.core.model.BatchStatusView
import dev.photovault.app.core.model.CompleteBatchResponse
import dev.photovault.app.core.model.CreateBatchRequest
import dev.photovault.app.core.model.CreateBatchResponse
import dev.photovault.app.core.model.CreateFileRequest
import dev.photovault.app.core.model.DashboardSnapshot
import dev.photovault.app.core.model.DeleteFolderResponse
import dev.photovault.app.core.model.DeletePhotoResponse
import dev.photovault.app.core.model.DownloadPhotoResponse
import dev.photovault.app.core.model.FlushMemoryRequest
import dev.photovault.app.core.model.GalleryScanResponse
import dev.photovault.app.core.model.GalleryStatusSnapshot
import dev.photovault.app.core.model.ImmichQueuesSnapshot
import dev.photovault.app.core.model.HealthResponse
import dev.photovault.app.core.model.ListPhotosResponse
import dev.photovault.app.core.model.LoginRequest
import dev.photovault.app.core.model.MemoryFlushResponse
import dev.photovault.app.core.model.OkResponse
import dev.photovault.app.core.model.PhotoView
import dev.photovault.app.core.model.RefreshBatchResponse
import dev.photovault.app.core.model.SessionResponse
import dev.photovault.app.core.model.StagingFlushResponse
import dev.photovault.app.core.model.StagingStatusResponse
import dev.photovault.app.core.model.StagingVerifyResponse
import dev.photovault.app.core.model.UploadIdsRequest
import dev.photovault.app.core.model.UploadPolicy
import dev.photovault.app.core.model.UsageReport
import dev.photovault.app.core.model.WarmCacheResponse
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import kotlinx.serialization.KSerializer
import kotlinx.serialization.json.Json
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.io.IOException
import java.net.URLEncoder
import java.util.concurrent.TimeUnit

interface AuthTokenProvider {
    fun sessionToken(): String?
    fun csrfToken(): String?
    fun baseUrl(): String
    fun onUnauthorized()
}

/**
 * HTTP client for the Photo Vault Go REST API using OkHttp + kotlinx.serialization.
 * Uses a separate R2 OkHttpClient without auth/CSRF interceptors for presigned PUT/GET URLs.
 */
class PhotoVaultApiClient(
    private val authProvider: AuthTokenProvider,
    debugLogging: Boolean = false,
) {
    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = false
        explicitNulls = false
    }

    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private val stateChangingMethods = setOf("POST", "PUT", "PATCH", "DELETE")

    val apiHttpClient: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .writeTimeout(30, TimeUnit.SECONDS)
        .addInterceptor(SafeLoggingInterceptor(debugLogging, "PhotoVaultApi"))
        .build()

    /** Clean OkHttpClient with zero backend auth headers for direct R2 presigned transfers. */
    val r2HttpClient: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(20, TimeUnit.SECONDS)
        .readTimeout(120, TimeUnit.SECONDS)
        .writeTimeout(300, TimeUnit.SECONDS)
        .retryOnConnectionFailure(true)
        .addInterceptor(SafeLoggingInterceptor(debugLogging, "PhotoVaultR2"))
        .build()

    /** Streaming client for authenticated backend local-first staging PUTs (matches 15m server deadline). */
    val localStagingHttpClient: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(20, TimeUnit.SECONDS)
        .readTimeout(120, TimeUnit.SECONDS)
        .writeTimeout(900, TimeUnit.SECONDS)
        .retryOnConnectionFailure(false)
        .addInterceptor(SafeLoggingInterceptor(debugLogging, "PhotoVaultStaging"))
        .build()

    /** Dedicated longer-timeout client for staging flush (verifies many objects against R2). */
    private val longActionHttpClient: OkHttpClient = apiHttpClient.newBuilder()
        .readTimeout(180, TimeUnit.SECONDS)
        .writeTimeout(60, TimeUnit.SECONDS)
        .build()

    /** WebSocket client with no read timeout and periodic pings for live dashboard updates. */
    private val wsHttpClient: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .pingInterval(20, TimeUnit.SECONDS)
        .retryOnConnectionFailure(true)
        .build()

    private val _backendReachable = MutableStateFlow(true)
    val backendReachable: StateFlow<Boolean> = _backendReachable.asStateFlow()

    suspend fun healthz(baseUrlOverride: String? = null): HealthResponse =
        request("GET", "/healthz", HealthResponse.serializer(), skipAuthCallback = true, baseUrlOverride = baseUrlOverride)

    suspend fun readyz(baseUrlOverride: String? = null): HealthResponse =
        request("GET", "/readyz", HealthResponse.serializer(), skipAuthCallback = true, baseUrlOverride = baseUrlOverride)

    suspend fun login(username: String, password: String, baseUrlOverride: String? = null): SessionResponse =
        request(
            method = "POST",
            path = "/api/v1/auth/login",
            serializer = SessionResponse.serializer(),
            bodyJson = json.encodeToString(LoginRequest.serializer(), LoginRequest(username, password)),
            skipAuthCallback = true,
            skipCsrf = true,
            skipAuthHeader = true,
            baseUrlOverride = baseUrlOverride,
        )

    suspend fun getSession(): SessionResponse =
        request("GET", "/api/v1/auth/session", SessionResponse.serializer(), skipAuthCallback = true)

    suspend fun logout(): OkResponse =
        request("POST", "/api/v1/auth/logout", OkResponse.serializer(), skipAuthCallback = true)

    suspend fun getMeta(): AppMetaResponse =
        request("GET", "/api/v1/meta", AppMetaResponse.serializer())

    suspend fun createUploadBatch(
        files: List<CreateFileRequest>,
        uploadMode: String? = null,
    ): CreateBatchResponse =
        request(
            method = "POST",
            path = "/api/v1/uploads/batches",
            serializer = CreateBatchResponse.serializer(),
            bodyJson = json.encodeToString(CreateBatchRequest.serializer(), CreateBatchRequest(files, uploadMode)),
        )

    /** Builds an authenticated, CSRF-protected PUT request for local-first staging uploads. */
    fun buildLocalStagingPutRequest(
        localUploadPath: String,
        body: okhttp3.RequestBody,
        contentType: String,
    ): Request {
        val base = UploadPolicy.normalizeBaseUrl(authProvider.baseUrl())
        if (base.isEmpty()) {
            throw ApiException(
                message = "Please configure your Photo Vault server URL.",
                status = 0,
                code = "missing_server_url",
                isNetworkError = true,
            )
        }
        val fullUrl = if (localUploadPath.startsWith("http://") || localUploadPath.startsWith("https://")) {
            localUploadPath
        } else {
            "$base${if (localUploadPath.startsWith("/")) localUploadPath else "/$localUploadPath"}"
        }
        val httpUrl = fullUrl.toHttpUrlOrNull()
            ?: throw ApiException("Invalid server URL: $base", 0, "invalid_url", isNetworkError = true)

        val builder = Request.Builder()
            .url(httpUrl)
            .header("Cache-Control", "no-store")
            .header("Content-Type", contentType.ifBlank { "application/octet-stream" })
            .put(body)

        val token = authProvider.sessionToken()
        if (!token.isNullOrBlank()) {
            builder.header("Authorization", "Bearer $token")
        }
        val csrf = authProvider.csrfToken()
        if (!csrf.isNullOrBlank()) {
            builder.header("X-CSRF-Token", csrf)
        }
        return builder.build()
    }

    internal fun parseErrorEnvelope(rawBody: String, statusCode: Int): Pair<String, String> {
        var code = "request_failed"
        var message = "Request failed ($statusCode)."
        if (rawBody.isNotBlank()) {
            try {
                val env = json.decodeFromString(ApiErrorEnvelope.serializer(), rawBody)
                if (env.error != null) {
                    code = env.error.code
                    message = env.error.message
                }
            } catch (_: Exception) {
                // Non-JSON error body
            }
        }
        return code to message
    }

    internal fun notifyUnauthorized() {
        authProvider.onUnauthorized()
    }

    suspend fun getUploadBatch(batchId: String): BatchStatusView =
        request("GET", "/api/v1/uploads/batches/${enc(batchId)}", BatchStatusView.serializer())

    suspend fun completeUploadBatch(
        batchId: String,
        uploadIds: List<String>? = null,
        deferGallerySync: Boolean = false,
    ): CompleteBatchResponse =
        request(
            method = "POST",
            path = "/api/v1/uploads/batches/${enc(batchId)}/complete",
            serializer = CompleteBatchResponse.serializer(),
            bodyJson = if (!uploadIds.isNullOrEmpty() || deferGallerySync) {
                json.encodeToString(
                    UploadIdsRequest.serializer(),
                    UploadIdsRequest(
                        uploadIds = uploadIds?.takeIf { it.isNotEmpty() },
                        deferGallerySync = if (deferGallerySync) true else null,
                    ),
                )
            } else {
                "{}"
            },
        )

    suspend fun refreshUploadBatch(batchId: String, uploadIds: List<String>? = null): RefreshBatchResponse =
        request(
            method = "POST",
            path = "/api/v1/uploads/batches/${enc(batchId)}/refresh",
            serializer = RefreshBatchResponse.serializer(),
            bodyJson = if (!uploadIds.isNullOrEmpty()) {
                json.encodeToString(UploadIdsRequest.serializer(), UploadIdsRequest(uploadIds))
            } else {
                "{}"
            },
        )

    suspend fun deleteUploadBatch(batchId: String): OkResponse =
        request("DELETE", "/api/v1/uploads/batches/${enc(batchId)}", OkResponse.serializer())

    suspend fun listPhotos(
        limit: Int = 50,
        cursor: String? = null,
        folder: String? = null,
        delimiter: Boolean = false,
        foldersOnly: Boolean = false,
        query: String? = null,
    ): ListPhotosResponse {
        val params = ArrayList<String>()
        params.add("limit=${limit.coerceIn(1, 1000)}")
        if (!cursor.isNullOrBlank()) params.add("cursor=${enc(cursor)}")
        if (!folder.isNullOrBlank()) params.add("folder=${enc(folder)}")
        if (delimiter) params.add("delimiter=true")
        if (foldersOnly) params.add("foldersOnly=true")
        if (!query.isNullOrBlank()) params.add("q=${enc(query.trim())}")
        val path = "/api/v1/photos?${params.joinToString("&")}"
        return request("GET", path, ListPhotosResponse.serializer())
    }

    suspend fun listFolders(
        limit: Int = 1000,
        cursor: String? = null,
        folder: String? = null,
    ): ListPhotosResponse = listPhotos(
        limit = limit,
        cursor = cursor,
        folder = folder,
        delimiter = true,
        foldersOnly = true,
    )

    suspend fun getPhoto(photoId: String): PhotoView =
        request("GET", "/api/v1/photos/${enc(photoId)}", PhotoView.serializer())

    suspend fun getPhotoDownload(photoId: String): DownloadPhotoResponse =
        request("GET", "/api/v1/photos/${enc(photoId)}/download", DownloadPhotoResponse.serializer())

    suspend fun deletePhoto(photoId: String): DeletePhotoResponse =
        request("DELETE", "/api/v1/photos/${enc(photoId)}", DeletePhotoResponse.serializer())

    suspend fun deleteFolder(folder: String): DeleteFolderResponse =
        request("DELETE", "/api/v1/folders?folder=${enc(folder)}", DeleteFolderResponse.serializer())

    suspend fun getStorageUsage(refresh: Boolean = false): UsageReport =
        request("GET", if (refresh) "/api/v1/storage/usage?refresh=true" else "/api/v1/storage/usage", UsageReport.serializer())

    suspend fun getStagingStatus(): StagingStatusResponse =
        request("GET", "/api/v1/storage/staging", StagingStatusResponse.serializer())

    suspend fun flushStaging(): StagingFlushResponse =
        request(
            method = "POST",
            path = "/api/v1/storage/staging/flush",
            serializer = StagingFlushResponse.serializer(),
            clientOverride = longActionHttpClient,
        )

    suspend fun verifyStaging(): StagingVerifyResponse =
        request(
            method = "POST",
            path = "/api/v1/storage/staging/verify",
            serializer = StagingVerifyResponse.serializer(),
            clientOverride = longActionHttpClient,
        )

    suspend fun flushMemory(clearRcloneCache: Boolean = false): MemoryFlushResponse =
        request(
            method = "POST",
            path = "/api/v1/storage/memory/flush",
            serializer = MemoryFlushResponse.serializer(),
            bodyJson = json.encodeToString(
                FlushMemoryRequest.serializer(),
                FlushMemoryRequest(clearRcloneCache = clearRcloneCache),
            ),
        )

    suspend fun getGalleryStatus(): GalleryStatusSnapshot =
        request("GET", "/api/v1/gallery/status", GalleryStatusSnapshot.serializer())

    suspend fun getImmichQueues(): ImmichQueuesSnapshot =
        request("GET", "/api/v1/gallery/queues", ImmichQueuesSnapshot.serializer())

    suspend fun triggerGalleryScan(): GalleryScanResponse =
        request("POST", "/api/v1/gallery/scan", GalleryScanResponse.serializer())

    suspend fun warmGalleryCache(): WarmCacheResponse =
        request("POST", "/api/v1/gallery/cache/warm", WarmCacheResponse.serializer())

    /**
     * Opens an authenticated WebSocket stream to `/api/v1/dashboard/ws` for instant,
     * low-latency dashboard updates without repeated REST polling.
     */
    fun openDashboardWebSocket(
        onSnapshot: (DashboardSnapshot) -> Unit,
        onConnectedChange: (Boolean) -> Unit,
        onClosedOrFailure: (Throwable?) -> Unit,
    ): WebSocket? {
        val base = UploadPolicy.normalizeBaseUrl(authProvider.baseUrl())
        val token = authProvider.sessionToken()
        if (base.isEmpty() || token.isNullOrBlank()) {
            onConnectedChange(false)
            return null
        }
        val wsBase = when {
            base.startsWith("https://", ignoreCase = true) -> "wss://" + base.substring(8)
            base.startsWith("http://", ignoreCase = true) -> "ws://" + base.substring(7)
            else -> return null
        }
        val url = "$wsBase/api/v1/dashboard/ws"
        val req = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Cache-Control", "no-store")
            .build()
        return wsHttpClient.newWebSocket(
            req,
            object : WebSocketListener() {
                override fun onOpen(webSocket: WebSocket, response: Response) {
                    _backendReachable.value = true
                    onConnectedChange(true)
                }

                override fun onMessage(webSocket: WebSocket, text: String) {
                    runCatching { json.decodeFromString(DashboardSnapshot.serializer(), text) }
                        .onSuccess { onSnapshot(it) }
                }

                override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                    onConnectedChange(false)
                    onClosedOrFailure(null)
                }

                override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                    onConnectedChange(false)
                    if (response?.code == 401) {
                        authProvider.onUnauthorized()
                    }
                    onClosedOrFailure(t)
                }
            },
        )
    }

    private suspend fun <T> request(
        method: String,
        path: String,
        serializer: KSerializer<T>,
        bodyJson: String? = null,
        skipAuthCallback: Boolean = false,
        skipCsrf: Boolean = false,
        skipAuthHeader: Boolean = false,
        baseUrlOverride: String? = null,
        clientOverride: OkHttpClient? = null,
    ): T = withContext(Dispatchers.IO) {
        val rawBase = baseUrlOverride ?: authProvider.baseUrl()
        val base = UploadPolicy.normalizeBaseUrl(rawBase)
        if (base.isEmpty()) {
            throw ApiException(
                message = "Please configure your Photo Vault server URL.",
                status = 0,
                code = "missing_server_url",
                isNetworkError = true,
            )
        }

        val fullUrl = "$base${if (path.startsWith("/")) path else "/$path"}"
        val httpUrl = fullUrl.toHttpUrlOrNull()
            ?: throw ApiException("Invalid server URL: $base", 0, "invalid_url", isNetworkError = true)

        val requestBuilder = Request.Builder()
            .url(httpUrl)
            .header("Cache-Control", "no-store")

        if (!skipAuthHeader) {
            val token = authProvider.sessionToken()
            if (!token.isNullOrBlank()) {
                requestBuilder.header("Authorization", "Bearer $token")
            }
        }

        if (method in stateChangingMethods && !skipCsrf) {
            val csrf = authProvider.csrfToken()
            if (!csrf.isNullOrBlank()) {
                requestBuilder.header("X-CSRF-Token", csrf)
            }
        }

        val reqBody = when {
            bodyJson != null -> bodyJson.toRequestBody(jsonMediaType)
            method == "POST" || method == "PUT" || method == "PATCH" -> ByteArray(0).toRequestBody(null)
            else -> null
        }
        requestBuilder.method(method, reqBody)

        val httpClient = clientOverride ?: apiHttpClient
        val response = try {
            httpClient.newCall(requestBuilder.build()).execute()
        } catch (e: IOException) {
            if (clientOverride == null) {
                _backendReachable.value = false
            }
            val message = if (clientOverride != null) {
                "Staging flush timed out or lost connection. Please check staging status and try again."
            } else {
                "Cannot reach Photo Vault backend ($base). Check that your server is online and Tailscale is connected."
            }
            throw ApiException(
                message = message,
                status = 0,
                code = "network_error",
                isNetworkError = true,
            )
        }

        _backendReachable.value = true

        response.use { resp ->
            val rawBody = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val (code, message) = parseErrorEnvelope(rawBody, resp.code)
                if (resp.code == 401 && !skipAuthCallback) {
                    authProvider.onUnauthorized()
                }
                throw ApiException(message = message, status = resp.code, code = code)
            }

            if (rawBody.isBlank()) {
                throw ApiException("Empty response from server.", resp.code, "empty_response")
            }

            json.decodeFromString(serializer, rawBody)
        }
    }

    private fun enc(value: String): String =
        URLEncoder.encode(value, Charsets.UTF_8.name()).replace("+", "%20")
}
