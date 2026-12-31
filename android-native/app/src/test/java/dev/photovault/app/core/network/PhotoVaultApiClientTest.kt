package dev.photovault.app.core.network

import dev.photovault.app.core.model.CreateFileRequest
import kotlinx.coroutines.test.runTest
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

class PhotoVaultApiClientTest {
    private lateinit var server: MockWebServer
    private var token: String? = "sess-secret-123"
    private var csrf: String? = "csrf-secret-456"
    private var unauthorizedCalls = 0
    private lateinit var client: PhotoVaultApiClient

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        unauthorizedCalls = 0
        val baseUrl = server.url("/").toString().trimEnd('/')
        client = PhotoVaultApiClient(
            authProvider = object : AuthTokenProvider {
                override fun sessionToken(): String? = token
                override fun csrfToken(): String? = csrf
                override fun baseUrl(): String = baseUrl
                override fun onUnauthorized() {
                    unauthorizedCalls++
                }
            },
            debugLogging = false,
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    @Test
    fun login_omitsAuthAndCsrfHeaders() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """{"authenticated":true,"username":"admin","csrfToken":"c1","expiresAt":"2026-12-30T00:00:00Z","sessionToken":"t1"}""",
                ),
        )
        val resp = client.login("admin", "pw")
        assertTrue(resp.authenticated)
        assertEquals("t1", resp.sessionToken)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/auth/login", recorded.path)
        assertNull(recorded.getHeader("Authorization"))
        assertNull(recorded.getHeader("X-CSRF-Token"))
    }

    @Test
    fun createBatch_sendsBearerCsrfAndPerFileFolder() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(201)
                .setBody(
                    """
                    {
                      "batchId": "b1",
                      "files": [
                        {
                          "uploadId": "u1",
                          "objectKey": "photos/trips/goa/1-a.jpg",
                          "uploadUrl": "https://r2.example.com/put?sig=abc",
                          "method": "PUT",
                          "headers": {"Content-Type": "image/jpeg"},
                          "expiresAt": "2026-12-30T00:00:00Z"
                        }
                      ]
                    }
                    """.trimIndent(),
                ),
        )
        val resp = client.createUploadBatch(
            listOf(
                CreateFileRequest("a.jpg", "image/jpeg", 1234L, folder = "trips/goa/"),
                CreateFileRequest("b.png", "image/png", 5678L, folder = null),
            ),
        )
        assertEquals("b1", resp.batchId)
        assertEquals("u1", resp.files.first().uploadId)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/uploads/batches", recorded.path)
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertEquals("csrf-secret-456", recorded.getHeader("X-CSRF-Token"))
        val body = recorded.body.readUtf8()
        assertTrue(body.contains("\"folder\":\"trips/goa/\""))
    }

    @Test
    fun completeBatch_preservesNonFatalGallerySyncError() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """
                    {
                      "batchId": "b1",
                      "status": "completed",
                      "completedCount": 1,
                      "failedCount": 0,
                      "pendingCount": 0,
                      "gallerySyncScheduled": false,
                      "gallerySyncError": "rclone unavailable",
                      "items": [
                        {
                          "uploadId": "u1",
                          "objectKey": "photos/2026/12/a.jpg",
                          "originalFilename": "a.jpg",
                          "contentType": "image/jpeg",
                          "declaredSize": 100,
                          "actualSize": 100,
                          "status": "completed",
                          "expiresAt": "2026-12-30T00:00:00Z",
                          "updatedAt": "2026-12-29T10:00:00Z"
                        }
                      ]
                    }
                    """.trimIndent(),
                ),
        )
        val resp = client.completeUploadBatch("b1", listOf("u1"))
        assertEquals("completed", resp.status)
        assertFalse(resp.gallerySyncScheduled)
        assertEquals("rclone unavailable", resp.gallerySyncError)
        assertEquals("completed", resp.items.single().status)
    }

    @Test
    fun listPhotos_encodesQueryParamsAndDelimiter() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"photos":[],"folders":["trips/goa/"],"folder":"trips/","hasMore":false}"""),
        )
        val resp = client.listPhotos(
            limit = 50,
            cursor = "tok+1",
            folder = "trips/",
            delimiter = true,
            query = "beach",
        )
        assertEquals(listOf("trips/goa/"), resp.folders)
        val recorded = server.takeRequest()
        val path = recorded.path.orEmpty()
        assertTrue(path.contains("limit=50"))
        assertTrue(path.contains("delimiter=true"))
        assertTrue(path.contains("q=beach"))
        assertTrue(path.contains("cursor=tok%2B1"))
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertNull(recorded.getHeader("X-CSRF-Token"))
    }

    @Test
    fun listFolders_sendsFoldersOnlyDelimiterAndLimit1000() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"photos":[],"folders":["trips/goa/"],"folder":"trips/","hasMore":false}"""),
        )
        val resp = client.listFolders(folder = "trips/")
        assertEquals(listOf("trips/goa/"), resp.folders)
        val recorded = server.takeRequest()
        val path = recorded.path.orEmpty()
        assertTrue(path.contains("limit=1000"))
        assertTrue(path.contains("delimiter=true"))
        assertTrue(path.contains("foldersOnly=true"))
        assertTrue(path.contains("folder=trips%2F"))
    }

    @Test
    fun unauthorizedResponse_invokesCallbackAndParsesEnvelope() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(401)
                .setBody("""{"error":{"code":"unauthorized","message":"session expired"}}"""),
        )
        var caught: ApiException? = null
        try {
            client.getMeta()
        } catch (e: ApiException) {
            caught = e
        }
        assertEquals(401, caught?.status)
        assertEquals("unauthorized", caught?.code)
        assertEquals("session expired", caught?.message)
        assertEquals(1, unauthorizedCalls)
    }

    @Test
    fun r2Client_neverSendsBackendAuthHeaders() = runTest {
        server.enqueue(MockResponse().setResponseCode(200))
        val url = server.url("/bucket/photo.jpg?X-Amz-Signature=secret")
        val req = Request.Builder()
            .url(url)
            .put(byteArrayOf(1, 2, 3).toRequestBody())
            .header("Content-Type", "image/jpeg")
            .build()
        client.r2HttpClient.newCall(req).execute().use { resp ->
            assertEquals(200, resp.code)
        }
        val recorded = server.takeRequest()
        assertNull(recorded.getHeader("Authorization"))
        assertNull(recorded.getHeader("X-CSRF-Token"))
    }

    @Test
    fun getMeta_parsesLocalStagingEnabledFlag() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """{"version":"1.0.0","maxUploadSizeBytes":104857600,"maxBatchSize":50,"localStagingEnabled":true,"localStagingMaxConcurrent":2}""",
                ),
        )
        val meta = client.getMeta()
        assertTrue(meta.localStagingEnabled)
        assertEquals(2, meta.localStagingMaxConcurrent)
    }

    @Test
    fun createBatchLocalMode_sendsUploadModeAndParsesLocalUploadUrl() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(201)
                .setBody(
                    """
                    {
                      "batchId": "b-local",
                      "uploadMode": "local",
                      "files": [
                        {
                          "uploadId": "u-local",
                          "objectKey": "photos/2026/12/a.jpg",
                          "uploadMode": "local",
                          "uploadUrl": "",
                          "localUploadUrl": "/api/v1/uploads/batches/b-local/items/u-local/content",
                          "method": "PUT",
                          "headers": {"Content-Type": "image/jpeg"},
                          "expiresAt": "2026-12-30T00:00:00Z"
                        }
                      ]
                    }
                    """.trimIndent(),
                ),
        )
        val resp = client.createUploadBatch(
            files = listOf(CreateFileRequest("a.jpg", "image/jpeg", 1234L)),
            uploadMode = "local",
        )
        assertEquals("local", resp.uploadMode)
        assertEquals("/api/v1/uploads/batches/b-local/items/u-local/content", resp.files.single().localUploadUrl)
        assertEquals("", resp.files.single().uploadUrl)

        val recorded = server.takeRequest()
        assertTrue(recorded.body.readUtf8().contains("\"uploadMode\":\"local\""))
    }

    @Test
    fun localStagingPutRequest_attachesBearerCsrfAndContentType() = runTest {
        server.enqueue(MockResponse().setResponseCode(202).setBody("""{"lifecycleState":"STAGED_LOCALLY"}"""))
        val req = client.buildLocalStagingPutRequest(
            localUploadPath = "/api/v1/uploads/batches/b-local/items/u-local/content",
            body = byteArrayOf(1, 2, 3).toRequestBody(),
            contentType = "image/jpeg",
        )
        client.localStagingHttpClient.newCall(req).execute().use { resp ->
            assertEquals(202, resp.code)
        }
        val recorded = server.takeRequest()
        assertEquals("PUT", recorded.method)
        assertEquals("/api/v1/uploads/batches/b-local/items/u-local/content", recorded.path)
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertEquals("csrf-secret-456", recorded.getHeader("X-CSRF-Token"))
        assertEquals("image/jpeg", recorded.getHeader("Content-Type"))
    }

    @Test
    fun parseErrorEnvelope_extracts507Message() {
        val (code, message) = client.parseErrorEnvelope(
            """{"error":{"code":"staging_capacity_exceeded","message":"local staging storage capacity exhausted; retry later"}}""",
            507,
        )
        assertEquals("staging_capacity_exceeded", code)
        assertEquals("local staging storage capacity exhausted; retry later", message)
    }
}
