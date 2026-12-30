package dev.photovault.app.core.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant

class UploadPolicyTest {

    @Test
    fun normalizeFolderPrefix_validAndEdgeCases() {
        assertEquals("", UploadPolicy.normalizeFolderPrefix("").getOrThrow())
        assertEquals("", UploadPolicy.normalizeFolderPrefix("   ").getOrThrow())
        assertEquals("", UploadPolicy.normalizeFolderPrefix("/").getOrThrow())
        assertEquals("trips/goa/", UploadPolicy.normalizeFolderPrefix("trips/goa").getOrThrow())
        assertEquals("trips/goa/", UploadPolicy.normalizeFolderPrefix(" trips/goa/ ").getOrThrow())
        assertEquals("2026/family/", UploadPolicy.normalizeFolderPrefix("2026/family///").getOrThrow())
    }

    @Test
    fun normalizeFolderPrefix_rejectsUnsafePaths() {
        assertTrue(UploadPolicy.normalizeFolderPrefix("/etc/passwd").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("../secret").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("trips/../secret").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("trips/./goa").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("trips\\goa").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("trips//goa").isFailure)
        assertTrue(UploadPolicy.normalizeFolderPrefix("bad\nfolder").isFailure)
    }

    @Test
    fun folderBreadcrumbsAndParent() {
        val crumbs = UploadPolicy.folderBreadcrumbs("trips/2026/goa/")
        assertEquals(
            listOf("trips" to "trips/", "2026" to "trips/2026/", "goa" to "trips/2026/goa/"),
            crumbs,
        )
        assertEquals("trips/2026/", UploadPolicy.parentFolder("trips/2026/goa/"))
        assertEquals("", UploadPolicy.parentFolder("trips/"))
        assertEquals("Default (YYYY/MM)", UploadPolicy.folderDisplayLabel(""))
        assertEquals("trips/goa", UploadPolicy.folderDisplayLabel("trips/goa/"))
    }

    @Test
    fun resolveMimeType_handlesHeicAndAlias() {
        assertEquals("image/heic", UploadPolicy.resolveMimeType("IMG_001.HEIC", ""))
        assertEquals("image/heic", UploadPolicy.resolveMimeType("IMG_001.heic", "application/octet-stream"))
        assertEquals("image/jpeg", UploadPolicy.resolveMimeType("photo.jpg", "image/jpg"))
        assertEquals("image/png", UploadPolicy.resolveMimeType("shot.png", "image/png; charset=binary"))
        assertEquals("image/avif", UploadPolicy.resolveMimeType("pic.avif", null))
        assertEquals("video/mp4", UploadPolicy.resolveMimeType("clip.MP4", ""))
        assertEquals("video/quicktime", UploadPolicy.resolveMimeType("movie.mov", "application/octet-stream"))
        assertEquals("video/webm", UploadPolicy.resolveMimeType("demo.webm", null))
    }

    @Test
    fun validatePhotoFile_checksSizeAndMime() {
        val meta = AppMetaResponse(
            maxUploadSizeBytes = 1024L,
            allowedMimeTypes = listOf("image/jpeg", "image/heic"),
        )
        assertTrue(UploadPolicy.validatePhotoFile("a.jpg", 500L, "image/jpeg", meta).valid)
        assertTrue(UploadPolicy.validatePhotoFile("b.heic", 500L, "", meta).valid)
        assertFalse(UploadPolicy.validatePhotoFile("c.jpg", 0L, "image/jpeg", meta).valid)
        assertFalse(UploadPolicy.validatePhotoFile("d.jpg", 2048L, "image/jpeg", meta).valid)
        assertFalse(UploadPolicy.validatePhotoFile("e.bmp", 100L, "image/bmp", meta).valid)
        assertFalse(UploadPolicy.validatePhotoFile("  ", 100L, "image/jpeg", meta).valid)
    }

    @Test
    fun normalizeBaseUrl_andSanitizeDisplayUrl() {
        assertEquals("http://100.64.0.10:8080", UploadPolicy.normalizeBaseUrl("100.64.0.10:8080/"))
        assertEquals("https://vault.example.com", UploadPolicy.normalizeBaseUrl("https://vault.example.com///"))
        assertEquals("", UploadPolicy.normalizeBaseUrl("ftp://example.com"))
        assertEquals("", UploadPolicy.sanitizeDisplayUrl("javascript:alert(1)"))
        assertEquals("https://immich.example.com", UploadPolicy.sanitizeDisplayUrl("https://immich.example.com/"))
    }

    @Test
    fun isPresignedExpired_respectsSkew() {
        val now = Instant.parse("2026-12-29T10:00:00Z").toEpochMilli()
        assertFalse(UploadPolicy.isPresignedExpired("2026-12-29T10:05:00Z", skewMs = 15_000L, nowMs = now))
        assertTrue(UploadPolicy.isPresignedExpired("2026-12-29T10:00:10Z", skewMs = 15_000L, nowMs = now))
        assertTrue(UploadPolicy.isPresignedExpired("2026-12-29T09:59:00Z", skewMs = 15_000L, nowMs = now))
        assertFalse(UploadPolicy.isPresignedExpired(null, nowMs = now))
    }

    @Test
    fun formatBytes_humanReadable() {
        assertEquals("0 B", UploadPolicy.formatBytes(0))
        assertEquals("512 B", UploadPolicy.formatBytes(512))
        assertEquals("1.0 KB", UploadPolicy.formatBytes(1024))
        assertEquals("2.5 MB", UploadPolicy.formatBytes((2.5 * 1024 * 1024).toLong()))
    }
}
