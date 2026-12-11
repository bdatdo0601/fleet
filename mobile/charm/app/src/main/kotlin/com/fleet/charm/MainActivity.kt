package com.fleet.charm

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.view.WindowManager
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.core.content.ContextCompat
import kotlinx.coroutines.delay

internal const val APPROVAL_WAKE_TIMEOUT_MS = 20_000L

internal fun shouldKeepScreenOn(state: CharmState): Boolean {
    return when (state) {
        CharmState.CONNECTING,
        CharmState.LISTENING,
        CharmState.THINKING,
        CharmState.SPEAKING,
        -> true
        else -> false
    }
}

class MainActivity : ComponentActivity() {
    private lateinit var controller: CharmController

    private val micPermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (granted) {
            controller.onTap(hasAudioPermission = true, onNeedPermission = {})
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        controller = CharmController(applicationContext)
        handleLaunchIntent(intent)

        setContent {
            val uiState by controller.uiState.collectAsState()
            val haptic = LocalHapticFeedback.current

            LaunchedEffect(uiState.state, uiState.pendingApprovals.isNotEmpty(), uiState.approvalNoticeSeq) {
                when {
                    shouldKeepScreenOn(uiState.state) -> {
                        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
                    }
                    uiState.pendingApprovals.isNotEmpty() && uiState.approvalNoticeSeq > 0 -> {
                        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
                        delay(APPROVAL_WAKE_TIMEOUT_MS)
                        window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
                    }
                    else -> {
                        window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
                    }
                }
            }

            AvatarScreen(
                uiState = uiState,
                onTap = {
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.onTap(hasAudioPermission = hasAudioPermission()) {
                        micPermissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                    }
                },
                onLongPress = {
                    haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                    controller.onLongPress()
                },
                onFinishListening = {
                    haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                    controller.finishListeningAndSend()
                },
                onCancelListening = {
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.cancelListening()
                },
                onApprove = { approvalId ->
                    haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                    controller.decideApproval(approvalId = approvalId, approve = true)
                },
                onDeny = { approvalId ->
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.decideApproval(approvalId = approvalId, approve = false)
                },
                onRefreshApprovals = {
                    controller.refreshApprovals()
                },
                onToggleStt = {
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.toggleSttMode()
                },
                onToggleSound = {
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.toggleSound()
                },
                onNewChat = {
                    haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                    controller.startNewConversation()
                },
                onReplayTurn = { turn ->
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.replayTurn(turn)
                },
                onReplayLatest = {
                    haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    controller.replayLatest()
                },
                onRefreshHistory = {
                    controller.refreshHistory()
                },
            )
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleLaunchIntent(intent)
    }

    override fun onStart() {
        super.onStart()
        controller.onForeground()
    }

    override fun onStop() {
        controller.onBackground()
        super.onStop()
    }

    override fun onDestroy() {
        val ctrl = controller
        ctrl.cancelSpeechInputOnMain()
        Thread({ ctrl.shutdown() }, "CharmShutdown").apply { isDaemon = true }.start()
        super.onDestroy()
    }

    private fun handleLaunchIntent(launchIntent: Intent?) {
        val shouldListen = launchIntent?.action == Intent.ACTION_ASSIST ||
            launchIntent?.getBooleanExtra(EXTRA_AUTO_LISTEN, false) == true
        if (!shouldListen) return
        controller.requestAutoListen(hasAudioPermission = hasAudioPermission()) {
            micPermissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
        }
    }

    private fun hasAudioPermission(): Boolean {
        return ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.RECORD_AUDIO,
        ) == PackageManager.PERMISSION_GRANTED
    }

    companion object {
        const val EXTRA_AUTO_LISTEN = "com.fleet.charm.EXTRA_AUTO_LISTEN"

        fun autoListenIntent(context: Context): Intent {
            return Intent(context, MainActivity::class.java).apply {
                action = Intent.ACTION_ASSIST
                putExtra(EXTRA_AUTO_LISTEN, true)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or
                    Intent.FLAG_ACTIVITY_SINGLE_TOP or
                    Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }
    }
}
