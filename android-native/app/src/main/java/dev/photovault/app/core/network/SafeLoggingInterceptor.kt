package dev.photovault.app.core.network

import android.util.Log
import okhttp3.Interceptor
import okhttp3.Response

/**
 * Debug-only HTTP logger that strictly redacts secrets:
 * - Never logs Authorization, X-CSRF-Token, or Cookie headers.
 * - Never logs query strings (so presigned R2 URL signatures cannot leak).
 * - Never logs request or response bodies.
 */
class SafeLoggingInterceptor(
    private val enabled: Boolean,
    private val tag: String = "PhotoVaultHttp",
) : Interceptor {
    override fun intercept(chain: Interceptor.Chain): Response {
        val request = chain.request()
        if (!enabled) return chain.proceed(request)

        val safeTarget = "${request.url.scheme}://${request.url.host}" +
            (if (request.url.port != 80 && request.url.port != 443) ":${request.url.port}" else "") +
            request.url.encodedPath
        val startNs = System.nanoTime()
        return try {
            val response = chain.proceed(request)
            val tookMs = (System.nanoTime() - startNs) / 1_000_000L
            safeLog("${request.method} $safeTarget -> ${response.code} (${tookMs}ms)")
            response
        } catch (t: Throwable) {
            val tookMs = (System.nanoTime() - startNs) / 1_000_000L
            safeLog("${request.method} $safeTarget -> FAILED ${t.javaClass.simpleName} (${tookMs}ms)")
            throw t
        }
    }

    private fun safeLog(msg: String) {
        try {
            Log.d(tag, msg)
        } catch (_: RuntimeException) {
            // Ignored in pure JVM unit tests where android.util.Log is not mocked.
        }
    }
}
