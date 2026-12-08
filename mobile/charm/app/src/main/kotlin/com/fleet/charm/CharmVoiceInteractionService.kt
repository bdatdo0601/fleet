package com.fleet.charm

import android.content.Intent
import android.os.Bundle
import android.service.voice.VoiceInteractionService
import android.service.voice.VoiceInteractionSession
import android.service.voice.VoiceInteractionSessionService
import android.speech.RecognitionService
import android.speech.SpeechRecognizer

class CharmVoiceInteractionService : VoiceInteractionService() {
    override fun onLaunchVoiceAssistFromKeyguard() {
        startActivity(MainActivity.autoListenIntent(this))
    }
}

class CharmVoiceInteractionSessionService : VoiceInteractionSessionService() {
    override fun onNewSession(args: Bundle?): VoiceInteractionSession {
        return CharmVoiceInteractionSession(this)
    }
}

class CharmRecognitionService : RecognitionService() {
    override fun onStartListening(recognizerIntent: Intent, listener: Callback) {
        listener.error(SpeechRecognizer.ERROR_CLIENT)
    }

    override fun onCancel(listener: Callback) {}

    override fun onStopListening(listener: Callback) {}
}

private class CharmVoiceInteractionSession(
    private val serviceContext: VoiceInteractionSessionService,
) : VoiceInteractionSession(serviceContext) {
    override fun onShow(args: Bundle?, showFlags: Int) {
        super.onShow(args, showFlags)
        val launchIntent = MainActivity.autoListenIntent(serviceContext)
        runCatching { startAssistantActivity(launchIntent) }
            .onFailure { serviceContext.startActivity(launchIntent) }
        hide()
        finish()
    }
}
