package com.goim.sdk.core

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.emptyFlow

/**
 * 推送厂商桥（FCM / APNs）。**不**打进 Core 的 fat 依赖；由自有 App / 宿主实现并注入。
 *
 * 登录且 IM 会话就绪后调用 [GoImSession.registerPushToken]；登出时 [GoImSession.deletePushToken]。
 */
@GoImSdkPreview
interface PushBridge {
    /** 当前设备推送令牌；未就绪或未集成厂商 SDK 时返回 null。 */
    suspend fun currentToken(): PushDeviceToken?

    /** token 刷新流（可为空）。 */
    fun tokenUpdates(): Flow<PushDeviceToken> = emptyFlow()
}

/** 上报给网关 `/device/push-token` 的载荷。 */
@GoImSdkPreview
data class PushDeviceToken(
    val token: String,
    /** `fcm` 或 `apns` */
    val provider: String,
    /** `android` / `ios` / `ipados` */
    val platform: String,
)

/** 未集成推送时的空实现。 */
@GoImSdkPreview
object NoopPushBridge : PushBridge {
    override suspend fun currentToken(): PushDeviceToken? = null
}
