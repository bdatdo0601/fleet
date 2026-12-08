package com.fleet.charm

import android.content.Context
import android.media.MediaRecorder
import android.os.Build
import java.io.File

class VoiceRecorder(private val context: Context) {
    private var recorder: MediaRecorder? = null
    private var outputFile: File? = null

    fun start() {
        cancel()
        val file = File(context.cacheDir, "voice_clip.m4a")
        if (file.exists()) {
            file.delete()
        }
        val mr = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            MediaRecorder(context)
        } else {
            @Suppress("DEPRECATION")
            MediaRecorder()
        }
        mr.apply {
            setAudioSource(MediaRecorder.AudioSource.MIC)
            setOutputFormat(MediaRecorder.OutputFormat.MPEG_4)
            setAudioEncoder(MediaRecorder.AudioEncoder.AAC)
            setAudioChannels(1)
            setAudioSamplingRate(16_000)
            setAudioEncodingBitRate(32_000)
            setOutputFile(file.absolutePath)
            prepare()
            start()
        }
        recorder = mr
        outputFile = file
    }

    fun stopAndReadBytes(): ByteArray {
        val mr = recorder ?: throw IllegalStateException("Recorder is not active")
        val file = outputFile ?: throw IllegalStateException("Recording file missing")
        recorder = null
        try {
            mr.stop()
        } finally {
            mr.reset()
            mr.release()
        }
        val bytes = file.readBytes()
        file.delete()
        outputFile = null
        return bytes
    }

    fun cancel() {
        val mr = recorder
        recorder = null
        if (mr != null) {
            runCatching { mr.stop() }
            runCatching { mr.reset() }
            runCatching { mr.release() }
        }
        outputFile?.delete()
        outputFile = null
    }
}
