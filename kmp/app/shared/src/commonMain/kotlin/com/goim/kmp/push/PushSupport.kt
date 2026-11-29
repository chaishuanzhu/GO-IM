package com.goim.kmp.push

import com.goim.kmp.model.User
import com.goim.kmp.network.GoImUserApi
import com.goim.kmp.network.createHttpClient
import com.goim.kmp.repository.SessionManager
import com.goim.kmp.repository.SessionState
import com.goim.sdk.core.NoopPushBridge
import com.goim.sdk.core.PushBridge
import com.goim.sdk.core.PushDeviceToken
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch

/**
 * 自有 App 推送协调：上报 / 注销 token，以及通知点击后的会话键。
 * 厂商 SDK 通过 [bridge] 注入（Android FCM / iOS APNs）；桌面端默认 [NoopPushBridge]。
 */
class PushCoordinator(
    private val manager: SessionManager,
    private val apiBaseUrl: () -> String,
    private val deviceId: () -> String,
    private val bridge: PushBridge = NoopPushBridge,
) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private val http = createHttpClient()
    private val _pendingConversation = MutableStateFlow<String?>(null)
    val pendingConversationKey: StateFlow<String?> = _pendingConversation.asStateFlow()

    fun start() {
        scope.launch {
            var lastUser: User? = null
            manager.state.collectLatest { state ->
                when (state) {
                    is SessionState.LoggedIn -> {
                        val user = state.session.user
                        lastUser = user
                        upload(user)
                        bridge.tokenUpdates().collect { tok ->
                            uploadToken(user, tok)
                        }
                    }
                    SessionState.LoggedOut -> {
                        val u = lastUser
                        lastUser = null
                        if (u != null) {
                            val id = deviceId()
                            if (id.isNotBlank()) {
                                runCatching { GoImUserApi(http, apiBaseUrl, u).deletePushToken(id) }
                            }
                        }
                    }
                }
            }
        }
    }

    /** 通知点击 / 冷启动 Intent：写入会话键（对端 uid 或 `g_` 群 ID）。 */
    fun onNotificationOpen(conversationKey: String?) {
        val key = conversationKey?.trim().orEmpty()
        _pendingConversation.value = key.ifEmpty { null }
    }

    suspend fun unregister() {
        val id = deviceId()
        if (id.isBlank()) return
        val user = (manager.state.value as? SessionState.LoggedIn)?.session?.user ?: return
        runCatching {
            GoImUserApi(http, apiBaseUrl, user).deletePushToken(id)
        }
    }

    private suspend fun upload(user: User) {
        val t = bridge.currentToken() ?: return
        uploadToken(user, t)
    }

    private suspend fun uploadToken(user: User, t: PushDeviceToken) {
        val id = deviceId()
        if (id.isBlank() || t.token.isBlank()) return
        runCatching {
            GoImUserApi(http, apiBaseUrl, user).registerPushToken(id, t.provider, t.platform, t.token)
        }
    }
}
