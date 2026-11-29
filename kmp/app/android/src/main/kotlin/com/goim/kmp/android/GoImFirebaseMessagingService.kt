package com.goim.kmp.android

import com.goim.kmp.push.FcmPushBridge
import com.goim.kmp.push.PushDeepLinks
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage

/**
 * FCM 回调：刷新 token 并在点击通知时带上 `conversation_id`。
 * 需 `google-services.json`；前台已连 IM 时系统通知可在宿主侧抑制。
 */
class GoImFirebaseMessagingService : FirebaseMessagingService() {
    override fun onNewToken(token: String) {
        FcmPushBridge.onNewToken(token)
    }

    override fun onMessageReceived(message: RemoteMessage) {
        val conv = message.data["conversation_id"]
        if (!conv.isNullOrBlank() && PushDeepLinks.appInForegroundConnected) {
            // 前台已连：不弹系统通知，会话内会实时收信。
            return
        }
        // 后台由系统托盘展示 notification 载荷；点击走 MainActivity Intent extras。
    }
}
