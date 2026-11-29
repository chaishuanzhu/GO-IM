package com.goim.kmp.push

import com.goim.sdk.core.PushBridge
import com.goim.sdk.core.PushDeviceToken
import com.google.firebase.messaging.FirebaseMessaging
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlin.coroutines.resume

actual fun createPlatformPushBridge(): PushBridge = FcmPushBridge

/**
 * FCM 桥：需配置 `google-services.json`。未初始化 Firebase 时 [currentToken] 返回 null。
 * [GoImFirebaseMessagingService] 刷新 token 时调用 [onNewToken]。
 */
object FcmPushBridge : PushBridge {
    private var cached: PushDeviceToken? = null
    private val updates = MutableSharedFlow<PushDeviceToken>(extraBufferCapacity = 1)

    fun onNewToken(token: String) {
        val t = token.trim()
        if (t.isEmpty()) return
        val device = PushDeviceToken(token = t, provider = "fcm", platform = "android")
        cached = device
        updates.tryEmit(device)
    }

    override suspend fun currentToken(): PushDeviceToken? {
        cached?.let { return it }
        return runCatching {
            val token = awaitFcmToken() ?: return null
            PushDeviceToken(token, "fcm", "android").also { cached = it }
        }.getOrNull()
    }

    override fun tokenUpdates(): Flow<PushDeviceToken> = updates.asSharedFlow()

    private suspend fun awaitFcmToken(): String? = suspendCancellableCoroutine { cont ->
        runCatching {
            FirebaseMessaging.getInstance().token.addOnCompleteListener { task ->
                if (cont.isActive) {
                    cont.resume(if (task.isSuccessful) task.result else null)
                }
            }
        }.onFailure {
            if (cont.isActive) cont.resume(null)
        }
    }
}
