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

    @Test
    fun getStagingStatus_parsesMemoryAndProcessHistory() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    """
                    {
                      "enabled": true,
                      "staging": {
                        "usedBytes": 16777216,
                        "maxBytes": 2147483648,
                        "pendingFiles": 1,
                        "processingFiles": 2,
                        "cleanupPendingFiles": 0,
                        "healthy": true
                      },
                      "memory": {
                        "supported": true,
                        "windowSeconds": 900,
                        "leakWarning": "mergerfs RSS grew significantly",
                        "system": { "totalBytes": 4294967296, "usedBytes": 1073741824, "availableBytes": 3221225472, "cachedBytes": 536870912 },
                        "mergerfs": { "found": true, "pid": 412, "rssBytes": 94371840, "threads": 12, "deltaBytes": 52428800 },
                        "rclone": { "found": true, "pid": 318, "rssBytes": 67108864, "threads": 9, "deltaBytes": 0 },
                        "photoVault": { "pid": 510, "rssBytes": 29360128, "goHeapAllocBytes": 9437184, "goroutines": 18 },
                        "history": [
                          { "ts": 1000, "mergerfsRssBytes": 41943040, "rcloneRssBytes": 67108864, "photoVaultRssBytes": 29360128, "systemUsedBytes": 1073741824 },
                          { "ts": 1900, "mergerfsRssBytes": 94371840, "rcloneRssBytes": 67108864, "photoVaultRssBytes": 29360128, "systemUsedBytes": 1073741824 }
                        ]
                      }
                    }
                    """.trimIndent(),
                ),
        )
        val res = client.getStagingStatus()
        assertTrue(res.enabled)
        assertTrue(res.memory!!.supported)
        assertEquals(412, res.memory!!.mergerfs.pid)
        assertEquals(94371840L, res.memory!!.mergerfs.rssBytes)
        assertEquals(2, res.memory!!.history.size)
        assertEquals("mergerfs RSS grew significantly", res.memory!!.leakWarning)
    }

    @Test
    fun flushMemory_sendsCsrfAndParsesResponse() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"ok":true,"freedGoHeapBytes":4194304,"rcloneCacheCleared":true}"""),
        )
        val res = client.flushMemory(clearRcloneCache = true)
        assertTrue(res.ok)
        assertEquals(4194304L, res.freedGoHeapBytes)
        assertTrue(res.rcloneCacheCleared)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/storage/memory/flush", recorded.path)
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertEquals("csrf-secret-456", recorded.getHeader("X-CSRF-Token"))
        assertTrue(recorded.body.readUtf8().contains("\"clearRcloneCache\":true"))
    }

    @Test
    fun deleteFolder_encodesPrefixSendsCsrfAndParsesResponse() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"ok":true,"folder":"trips/goa/","deletedCount":5,"failedCount":0,"hasMore":false,"gallerySyncScheduled":true}"""),
        )
        val res = client.deleteFolder("trips/goa/")
        assertTrue(res.ok)
        assertEquals("trips/goa/", res.folder)
        assertEquals(5, res.deletedCount)
        assertTrue(res.gallerySyncScheduled)

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/folders?folder=trips%2Fgoa%2F", recorded.path)
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertEquals("csrf-secret-456", recorded.getHeader("X-CSRF-Token"))
    }

    @Test
    fun flushStaging_sendsCsrfAndParsesResult() = runTest {
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"ok":true,"removedFiles":4,"freedBytes":16777216,"tempFilesRemoved":1,"skippedUnverifiedCount":2,"failedCount":0}"""),
        )
        val res = client.flushStaging()
        assertTrue(res.ok)
        assertEquals(4, res.removedFiles)
        assertEquals(16777216L, res.freedBytes)
        assertEquals(1, res.tempFilesRemoved)
        assertEquals(2, res.skippedUnverifiedCount)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/storage/staging/flush", recorded.path)
        assertEquals("Bearer sess-secret-123", recorded.getHeader("Authorization"))
        assertEquals("csrf-secret-456", recorded.getHeader("X-CSRF-Token"))
    }
}
