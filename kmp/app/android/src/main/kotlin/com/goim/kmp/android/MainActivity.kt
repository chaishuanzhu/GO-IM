package com.goim.kmp.android

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import com.goim.kmp.App
import com.goim.kmp.push.PushDeepLinks

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        capturePushIntent(intent)
        setContent { App() }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        capturePushIntent(intent)
    }

    private fun capturePushIntent(intent: Intent?) {
        val key = intent?.getStringExtra("conversation_id")
            ?: intent?.extras?.getString("conversation_id")
        if (!key.isNullOrBlank()) {
            PushDeepLinks.lastConversationKey = key
        }
    }
}
