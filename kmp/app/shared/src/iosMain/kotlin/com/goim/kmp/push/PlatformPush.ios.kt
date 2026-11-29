@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.push

import com.goim.sdk.core.PushBridge
import com.goim.sdk.core.PushDeviceToken
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.asSharedFlow

actual fun createPlatformPushBridge(): PushBridge = ApnsPushBridge

/**
 * APNs 桥：由 AppDelegate / UIApplication 在拿到 device token 后调用 [ApnsPushBridge.updateToken]。
 * 不把厂商 SDK 打进 Core。
 */
object ApnsPushBridge : PushBridge {
    private var cached: PushDeviceToken? = null
    private val updates = MutableSharedFlow<PushDeviceToken>(extraBufferCapacity = 1)

    fun updateToken(hexToken: String) {
        val t = hexToken.trim()
        if (t.isEmpty()) return
        val device = PushDeviceToken(token = t, provider = "apns", platform = "ios")
        cached = device
        updates.tryEmit(device)
    }

    override suspend fun currentToken(): PushDeviceToken? = cached

    override fun tokenUpdates(): Flow<PushDeviceToken> = updates.asSharedFlow()
}
