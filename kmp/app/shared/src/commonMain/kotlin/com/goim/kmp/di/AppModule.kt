@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.di

import com.goim.kmp.common.LogBuffer
import com.goim.kmp.common.PlatformContext
import com.goim.kmp.domain.AuthRepository
import com.goim.kmp.domain.LoginUseCase
import com.goim.kmp.domain.ServerSettingsRepository
import com.goim.kmp.push.PushCoordinator
import com.goim.kmp.push.createPlatformPushBridge
import com.goim.sdk.core.GoImClient
import com.goim.sdk.core.GoImConfig
import com.goim.sdk.core.PushBridge
import org.koin.core.context.startKoin
import org.koin.dsl.module
import org.koin.mp.KoinPlatform

/**
 * 设备级单例：官方客户端完全通过 [GoImClient.create] 接入 SDK，
 * 与第三方接入方保持一致的初始化路径。
 */
fun appModule(context: PlatformContext) = module {
    single { context }
    single {
        GoImClient.create(
            config = GoImConfig(serverUrl = ""),
            context = get(),
        )
    }
    single { get<GoImClient>().httpClient }
    single<ServerSettingsRepository> { get<GoImClient>().settings }
    single { get<GoImClient>().api }
    single<AuthRepository> { get<GoImClient>().auth }
    single { LoginUseCase(get()) }
    single { get<GoImClient>().sessionManager }
    single<PushBridge> { createPlatformPushBridge() }
    single {
        val settings = get<ServerSettingsRepository>()
        PushCoordinator(
            manager = get(),
            apiBaseUrl = { settings.apiBaseUrl.value },
            deviceId = { settings.deviceId },
            bridge = get(),
        ).also { it.start() }
    }
}

fun initKoin(context: PlatformContext) {
    if (KoinPlatform.getKoinOrNull() != null) return
    LogBuffer.install()
    startKoin { modules(appModule(context)) }
}
