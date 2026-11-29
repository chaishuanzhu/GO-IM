package com.goim.kmp.push

import com.goim.sdk.core.PushBridge

/** 平台推送桥；Android = FCM，iOS = APNs，桌面 = Noop。 */
expect fun createPlatformPushBridge(): PushBridge
