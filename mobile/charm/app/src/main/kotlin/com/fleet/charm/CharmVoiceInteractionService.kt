package com.fleet.charm

import android.content.Intent
import android.os.Bundle
import android.service.voice.VoiceInteractionService
import android.service.voice.VoiceInteractionSession
import android.service.voice.VoiceInteractionSessionService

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

private class CharmVoiceInteractionSession(
    private val serviceContext: VoiceInteractionSessionService,
) : VoiceInteractionSession(serviceContext) {
    override fun onShow(args: Bundle?, showFlags: Int) {
        super.onShow(args, showFlags)
        serviceContext.startActivity(
            MainActivity.autoListenIntent(serviceContext).apply {
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            },
        )
        hide()
        finish()
    }
}
