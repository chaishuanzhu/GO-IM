@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.push

import com.goim.sdk.core.PushBridge

/** 平台推送桥；Android = FCM（app 注入），iOS = APNs，桌面 = Noop。 */
expect fun createPlatformPushBridge(): PushBridge
