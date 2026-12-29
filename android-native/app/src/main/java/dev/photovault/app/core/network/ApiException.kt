package dev.photovault.app.core.network

class ApiException(
    override val message: String,
    val status: Int,
    val code: String,
    val isNetworkError: Boolean = false,
) : Exception(message) {
    val isUnauthorized: Boolean get() = status == 401
}
