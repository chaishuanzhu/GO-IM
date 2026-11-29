package com.goim.kmp.push

import com.goim.sdk.core.NoopPushBridge
import com.goim.sdk.core.PushBridge

actual fun createPlatformPushBridge(): PushBridge = NoopPushBridge
