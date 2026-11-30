package com.goim.kmp.push

import kotlin.concurrent.Volatile

/** 进程级推送点击状态（Android Service / Activity 与 Compose 共享）。 */
object PushDeepLinks {
    @Volatile
    var appInForegroundConnected: Boolean = false

    @Volatile
    var lastConversationKey: String? = null
}
