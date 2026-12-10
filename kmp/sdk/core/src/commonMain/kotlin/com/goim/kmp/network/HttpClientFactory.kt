package com.goim.kmp.network

import com.goim.kmp.common.devicePlatform
import io.ktor.client.HttpClient
import io.ktor.client.HttpClientConfig
import io.ktor.client.engine.HttpClientEngine
import io.ktor.client.plugins.DefaultRequest
import io.ktor.client.plugins.HttpTimeout
import io.ktor.client.plugins.contentnegotiation.ContentNegotiation
import io.ktor.client.plugins.websocket.WebSockets
import io.ktor.client.request.header
import io.ktor.serialization.kotlinx.json.json
import kotlinx.serialization.json.Json

internal val apiJson = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
}

/**
 * 客户端应用准入标识：随每个 HTTP 请求与 WebSocket 握手自动注入
 * `X-App-Id` / `X-Client-Platform` / `X-Client-Package`。
 */
data class ClientAppIdentity(
    val appId: String = DEFAULT_APP_ID,
    val platform: String = devicePlatform,
    val packageName: String = defaultPackageForPlatform(platform),
) {
    companion object {
        const val DEFAULT_APP_ID = "app_goim_official"

        fun defaultPackageForPlatform(platform: String): String = when (platform) {
            "android", "ios", "ipados" -> "com.goim.kmp"
            else -> "com.goim.kmp.desktop"
        }
    }
}

/** OkHttp（Android / Desktop）或 Darwin（iOS）。 */
expect fun defaultHttpEngine(): HttpClientEngine

/** 全局共用一个客户端：REST + WebSocket。单次请求超时在 [GoImApi] 里按请求设置。 */
fun createHttpClient(
    engine: HttpClientEngine = defaultHttpEngine(),
    appIdentity: ClientAppIdentity = ClientAppIdentity(),
): HttpClient = HttpClient(engine) { configure(appIdentity) }

internal fun HttpClientConfig<*>.configure(appIdentity: ClientAppIdentity = ClientAppIdentity()) {
    expectSuccess = false
    install(DefaultRequest) {
        if (appIdentity.appId.isNotBlank()) header("X-App-Id", appIdentity.appId)
        if (appIdentity.platform.isNotBlank()) header("X-Client-Platform", appIdentity.platform)
        if (appIdentity.packageName.isNotBlank()) header("X-Client-Package", appIdentity.packageName)
    }
    install(ContentNegotiation) { json(apiJson) }
    install(WebSockets)
    install(HttpLogging)
    install(HttpTimeout) {
        connectTimeoutMillis = 10_000
    }
}
