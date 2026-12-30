package dev.photovault.app.work

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class UploadWorkerBatchErrorTest {

    @Test
    fun parseBatchFileError_extractsIndexAndReason() {
        val parsed = UploadWorker.parseBatchFileError(
            "file[3]: size 350000000 exceeds maximum 314572800 bytes",
        )
        assertEquals(3 to "size 350000000 exceeds maximum 314572800 bytes", parsed)
    }

    @Test
    fun parseBatchFileError_handlesZeroIndexAndWhitespace() {
        val parsed = UploadWorker.parseBatchFileError(
            "  file[0]: unsupported content type \"image/bmp\"  ",
        )
        assertEquals(0 to "unsupported content type \"image/bmp\"", parsed)
    }

    @Test
    fun parseBatchFileError_returnsNullForNonPerFileErrors() {
        assertNull(UploadWorker.parseBatchFileError(null))
        assertNull(UploadWorker.parseBatchFileError(""))
        assertNull(UploadWorker.parseBatchFileError("batch size 101 exceeds maximum 100"))
        assertNull(UploadWorker.parseBatchFileError("insufficient storage quota"))
        assertNull(UploadWorker.parseBatchFileError("file[-1]: invalid"))
    }
}
