@file:OptIn(com.goim.sdk.core.GoImSdkPreview::class)

package com.goim.kmp.android

import android.app.Application
import com.goim.kmp.di.initKoin
import com.goim.kmp.push.AndroidPushBridge

class GoImApplication : Application() {
    override fun onCreate() {
        super.onCreate()
        AndroidPushBridge.install(FcmPushBridge)
        initKoin(this)
    }
}
