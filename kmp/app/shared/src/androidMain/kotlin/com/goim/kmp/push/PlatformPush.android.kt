@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.push

import com.goim.sdk.core.NoopPushBridge
import com.goim.sdk.core.PushBridge
import com.goim.sdk.core.PushDeviceToken
import kotlinx.coroutines.flow.Flow
import kotlin.concurrent.Volatile

/**
 * Android 推送桥入口：FCM 实现放在 `app/android`（[AndroidPushBridge.install]），
 * shared 不依赖 `com.google.firebase`，避免 IDE / 分析 classpath 报 Unresolved reference google。
 */
object AndroidPushBridge {
    @Volatile
    var delegate: PushBridge = NoopPushBridge
        private set

    fun install(bridge: PushBridge) {
        delegate = bridge
    }
}

private class DelegatingPushBridge : PushBridge {
    override suspend fun currentToken(): PushDeviceToken? = AndroidPushBridge.delegate.currentToken()
    override fun tokenUpdates(): Flow<PushDeviceToken> = AndroidPushBridge.delegate.tokenUpdates()
}

actual fun createPlatformPushBridge(): PushBridge = DelegatingPushBridge()
