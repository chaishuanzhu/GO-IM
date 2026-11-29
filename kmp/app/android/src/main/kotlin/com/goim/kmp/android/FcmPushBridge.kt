@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.android

import co.touchlab.kermit.Logger
import com.goim.sdk.core.PushBridge
import com.goim.sdk.core.PushDeviceToken
import com.google.firebase.messaging.FirebaseMessaging
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlin.coroutines.resume

/**
 * FCM 桥：需配置 `google-services.json`。未初始化 Firebase 时 [currentToken] 返回 null。
 * [GoImFirebaseMessagingService] 刷新 token 时调用 [onNewToken]。
 */
object FcmPushBridge : PushBridge {
    private val log = Logger.withTag("Push/FCM")
    private var cached: PushDeviceToken? = null
    private val updates = MutableSharedFlow<PushDeviceToken>(extraBufferCapacity = 1)

    fun onNewToken(token: String) {
        val t = token.trim()
        if (t.isEmpty()) {
            log.w { "Firebase returned empty token in onNewToken()" }
            return
        }
        val device = PushDeviceToken(token = t, provider = "fcm", platform = "android")
        cached = device
        updates.tryEmit(device)
        log.i { "Received refreshed FCM token len=${t.length}" }
    }

    override suspend fun currentToken(): PushDeviceToken? {
        cached?.let {
            log.i { "Using cached FCM token len=${it.token.length}" }
            return it
        }
        return runCatching {
            val token = awaitFcmToken() ?: return null
            PushDeviceToken(token, "fcm", "android").also {
                cached = it
                log.i { "Fetched FCM token from Firebase len=${token.length}" }
            }
        }.onFailure {
            log.e(it) { "Failed to fetch FCM token from Firebase" }
        }.getOrNull()
    }

    override fun tokenUpdates(): Flow<PushDeviceToken> = updates.asSharedFlow()

    private suspend fun awaitFcmToken(): String? = suspendCancellableCoroutine { cont ->
        runCatching {
            FirebaseMessaging.getInstance().token.addOnCompleteListener { task ->
                if (cont.isActive) {
                    if (task.isSuccessful) {
                        val token = task.result
                        log.i { "Firebase token task succeeded len=${token?.length ?: 0}" }
                        cont.resume(token)
                    } else {
                        log.e(task.exception) { "Firebase token task failed" }
                        cont.resume(null)
                    }
                }
            }
        }.onFailure {
            log.e(it) { "FirebaseMessaging.getInstance().token threw" }
            if (cont.isActive) cont.resume(null)
        }
    }
}
