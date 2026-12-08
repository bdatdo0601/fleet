package com.fleet.charm

import android.content.Context
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import nebulanet.Client
import nebulanet.Nebulanet
import nebulanet.SSEHandler
import nebulanet.StreamHandle
import org.json.JSONArray
import org.json.JSONObject
import java.util.Locale
import java.util.TimeZone
import java.util.UUID

enum class CharmState {
    UNCONFIGURED,
    IDLE,
    CONNECTING,
    LISTENING,
    THINKING,
    SPEAKING,
    ERROR,
}

data class CharmUiState(
    val state: CharmState = CharmState.UNCONFIGURED,
    val caption: String = "Checking config...",
    val subStatus: String = "pw3-charm",
    val topicId: String = "",
    val localIp: String = "",
    val publicKeyShort: String = "",
)

class CharmController(private val appContext: Context) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val recorder = VoiceRecorder(appContext)
    private val _uiState = MutableStateFlow(CharmUiState())
    val uiState: StateFlow<CharmUiState> = _uiState.asStateFlow()

    private var keypair: LocalKeypair? = null
    private var config: CharmConfig? = null
    private var client: Client? = null
    private var sseHandle: StreamHandle? = null
    private var activeTopicId: String = ""
    private var streamingBuffer = StringBuilder()

    private var recordTimeoutJob: Job? = null
    private var idleDisconnectJob: Job? = null

    private var tts: TextToSpeech? = null
    private var ttsReady = false

    init {
        initTts()
        scope.launch(Dispatchers.IO) {
            val kp = runCatching { CharmConfigStore.ensureKeypair(appContext) }.getOrNull()
            keypair = kp
            reloadConfigInternal(kp)
        }
    }

    private fun initTts() {
        tts = TextToSpeech(appContext) { status ->
            if (status == TextToSpeech.SUCCESS) {
                tts?.language = Locale.US
                tts?.setSpeechRate(1.06f)
                tts?.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) {}
                    override fun onDone(utteranceId: String?) {
                        scope.launch {
                            if (_uiState.value.state == CharmState.SPEAKING) {
                                _uiState.value = _uiState.value.copy(
                                    state = CharmState.IDLE,
                                    subStatus = statusTag(),
                                )
                                scheduleIdleDisconnect()
                            }
                        }
                    }

                    @Deprecated("Deprecated in Java")
                    override fun onError(utteranceId: String?) {
                        onDone(utteranceId)
                    }

                    override fun onError(utteranceId: String?, errorCode: Int) {
                        onDone(utteranceId)
                    }
                })
                ttsReady = true
            }
        }
    }

    private fun reloadConfigInternal(kp: LocalKeypair?) {
        val cfg = CharmConfigStore.loadConfig(appContext)
        config = cfg
        val keyHint = kp?.publicKeyPem
            ?.lines()
            ?.firstOrNull { !it.startsWith("-----") && it.isNotBlank() }
            ?.take(12)
            .orEmpty()

        if (cfg == null) {
            _uiState.value = CharmUiState(
                state = CharmState.UNCONFIGURED,
                caption = "Push charm_config.json via ADB",
                subStatus = if (keyHint.isNotEmpty()) "Key: $keyHint..." else "No config",
                publicKeyShort = keyHint,
            )
        } else {
            _uiState.value = CharmUiState(
                state = CharmState.IDLE,
                caption = "Tap to talk",
                subStatus = cfg.deviceName,
                publicKeyShort = keyHint,
            )
        }
    }

    fun onTap(hasAudioPermission: Boolean, onNeedPermission: () -> Unit) {
        when (_uiState.value.state) {
            CharmState.UNCONFIGURED -> {
                scope.launch(Dispatchers.IO) {
                    keypair?.let { CharmConfigStore.logPublicKey(it.publicKeyPem) }
                    reloadConfigInternal(keypair)
                }
            }
            CharmState.IDLE, CharmState.ERROR -> {
                if (!hasAudioPermission) {
                    onNeedPermission()
                    return
                }
                startListening()
            }
            CharmState.LISTENING -> stopListeningAndSend()
            CharmState.SPEAKING -> {
                stopSpeaking()
                if (!hasAudioPermission) {
                    onNeedPermission()
                    return
                }
                startListening()
            }
            CharmState.CONNECTING, CharmState.THINKING -> Unit
        }
    }

    fun onLongPress() {
        val current = _uiState.value.state
        if (current == CharmState.IDLE || current == CharmState.ERROR) {
            activeTopicId = ""
            streamingBuffer.clear()
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                topicId = "",
                caption = "New conversation",
                subStatus = statusTag(),
            )
        }
    }

    fun onForeground() {
        idleDisconnectJob?.cancel()
        if (_uiState.value.state == CharmState.UNCONFIGURED) {
            scope.launch(Dispatchers.IO) { reloadConfigInternal(keypair) }
        }
    }

    fun onBackground() {
        if (_uiState.value.state == CharmState.LISTENING) {
            recordTimeoutJob?.cancel()
            recorder.cancel()
            _uiState.value = _uiState.value.copy(state = CharmState.IDLE, caption = "Cancelled")
        }
        if (_uiState.value.state == CharmState.IDLE || _uiState.value.state == CharmState.ERROR) {
            scheduleIdleDisconnect(delayMs = 15_000L)
        }
    }

    fun shutdown() {
        recordTimeoutJob?.cancel()
        idleDisconnectJob?.cancel()
        recorder.cancel()
        runCatching { tts?.stop() }
        runCatching { tts?.shutdown() }
        disconnectInternal()
        scope.cancel()
    }

    private fun startListening() {
        idleDisconnectJob?.cancel()
        stopSpeaking()
        runCatching {
            recorder.start()
        }.onFailure { err ->
            Log.e(TAG, "Failed to start audio recorder", err)
            _uiState.value = _uiState.value.copy(
                state = CharmState.ERROR,
                caption = "Mic unavailable",
            )
            return
        }

        _uiState.value = _uiState.value.copy(
            state = CharmState.LISTENING,
            caption = "Listening...",
            subStatus = "Tap to send",
        )

        recordTimeoutJob?.cancel()
        recordTimeoutJob = scope.launch {
            delay(MAX_RECORD_MS)
            if (_uiState.value.state == CharmState.LISTENING) {
                stopListeningAndSend()
            }
        }
    }

    private fun stopListeningAndSend() {
        recordTimeoutJob?.cancel()
        val audioBytes = runCatching { recorder.stopAndReadBytes() }.getOrElse { err ->
            Log.e(TAG, "Failed to read recorded clip", err)
            _uiState.value = _uiState.value.copy(state = CharmState.ERROR, caption = "Recording failed")
            return
        }
        if (audioBytes.size < 256) {
            _uiState.value = _uiState.value.copy(state = CharmState.IDLE, caption = "Tap to talk")
            return
        }

        val cfg = config ?: return
        val kp = keypair ?: return
        streamingBuffer.clear()
        _uiState.value = _uiState.value.copy(
            state = CharmState.CONNECTING,
            caption = if (client == null) "Connecting..." else "Sending...",
            subStatus = cfg.deviceName,
        )

        scope.launch(Dispatchers.IO) {
            runCatching {
                val activeClient = ensureConnected(cfg, kp)
                _uiState.value = _uiState.value.copy(
                    state = CharmState.THINKING,
                    caption = "Uploading voice...",
                    localIp = activeClient.localIP(),
                )

                val uploadResp = activeClient.uploadFile(
                    "/v1/assistant/files",
                    "file",
                    "voice.m4a",
                    "audio/mp4",
                    audioBytes,
                )
                val fileId = JSONObject(uploadResp).getJSONObject("file").getString("id")

                val msgBody = JSONObject()
                    .put("channel", cfg.channel)
                    .put("content", "")
                    .put("file_ids", JSONArray().put(fileId))
                    .put(
                        "client_context",
                        JSONObject()
                            .put("device", cfg.deviceName)
                            .put("timezone", TimeZone.getDefault().id)
                            .put("modality", "voice"),
                    )
                if (activeTopicId.isNotEmpty()) {
                    msgBody.put("topic_id", activeTopicId)
                }

                val postResp = activeClient.postJSON("/v1/assistant/messages", msgBody.toString())
                val postedTopic = JSONObject(postResp).optJSONObject("message")?.optString("topic_id", "").orEmpty()
                if (postedTopic.isNotEmpty()) {
                    activeTopicId = postedTopic
                }
                _uiState.value = _uiState.value.copy(
                    state = CharmState.THINKING,
                    topicId = activeTopicId,
                    caption = "Thinking...",
                    subStatus = statusTag(),
                )
            }.onFailure { err ->
                Log.e(TAG, "Voice turn failed", err)
                _uiState.value = _uiState.value.copy(
                    state = CharmState.ERROR,
                    caption = err.message?.take(80) ?: "Send failed",
                )
                scheduleIdleDisconnect()
            }
        }
    }

    private fun ensureConnected(cfg: CharmConfig, kp: LocalKeypair): Client {
        client?.let { existing ->
            if (sseHandle != null) return existing
        }
        disconnectInternal()
        val resolvedYaml = cfg.resolveNebulaYaml(kp.privateKeyPem)
        val created = Nebulanet.newClient(resolvedYaml, cfg.baseUrl, cfg.tlsCaPem, 15_000L)
        client = created
        sseHandle = created.startSSE("/v1/assistant/stream", object : SSEHandler {
            override fun onEvent(eventType: String, data: String) {
                handleSseEvent(cfg.channel, eventType, data)
            }

            override fun onError(errMsg: String) {
                Log.w(TAG, "SSE error: $errMsg")
                scope.launch {
                    sseHandle = null
                    if (_uiState.value.state == CharmState.THINKING) {
                        _uiState.value = _uiState.value.copy(
                            state = CharmState.ERROR,
                            caption = "Stream interrupted",
                        )
                    }
                }
            }

            override fun onClose() {
                sseHandle = null
            }
        })
        return created
    }

    private fun handleSseEvent(expectedChannel: String, eventType: String, rawData: String) {
        if (eventType == "ready" || rawData.isBlank()) return
        val ev = runCatching { JSONObject(rawData) }.getOrNull() ?: return
        val evChannel = ev.optString("channel_id", "")
        if (evChannel.isNotEmpty() && evChannel != expectedChannel) return

        val evTopic = ev.optString("topic_id", "")
        if (activeTopicId.isNotEmpty() && evTopic.isNotEmpty() && evTopic != activeTopicId) {
            return
        }

        when (eventType) {
            "run_start" -> {
                if (activeTopicId.isEmpty() && evTopic.isNotEmpty()) {
                    activeTopicId = evTopic
                }
                streamingBuffer.clear()
                scope.launch {
                    _uiState.value = _uiState.value.copy(
                        state = CharmState.THINKING,
                        topicId = activeTopicId,
                        caption = "Thinking...",
                    )
                }
            }
            "tool_start" -> {
                val toolName = ev.optJSONObject("data")?.optString("name", "").orEmpty()
                if (toolName.isNotEmpty()) {
                    scope.launch {
                        _uiState.value = _uiState.value.copy(
                            state = CharmState.THINKING,
                            subStatus = toolName,
                        )
                    }
                }
            }
            "delta" -> {
                val delta = ev.optJSONObject("data")?.optString("delta", "").orEmpty()
                if (delta.isNotEmpty()) {
                    streamingBuffer.append(delta)
                    val preview = streamingBuffer.toString().trim()
                    scope.launch {
                        _uiState.value = _uiState.value.copy(
                            state = CharmState.THINKING,
                            caption = preview.takeLast(120),
                        )
                    }
                }
            }
            "message_done" -> {
                val msg = ev.optJSONObject("data") ?: return
                if (msg.optString("role", "") != "assistant") return
                val reply = msg.optString("content", "").trim()
                val msgTopic = msg.optString("topic_id", evTopic)
                if (msgTopic.isNotEmpty()) {
                    activeTopicId = msgTopic
                }
                streamingBuffer.clear()
                scope.launch {
                    speakReply(reply)
                }
            }
        }
    }

    private fun speakReply(reply: String) {
        if (reply.isBlank()) {
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                caption = "Done",
                subStatus = statusTag(),
            )
            scheduleIdleDisconnect()
            return
        }
        _uiState.value = _uiState.value.copy(
            state = CharmState.SPEAKING,
            topicId = activeTopicId,
            caption = reply,
            subStatus = "Speaking",
        )
        if (ttsReady) {
            val utteranceId = UUID.randomUUID().toString()
            tts?.speak(reply, TextToSpeech.QUEUE_FLUSH, null, utteranceId)
        } else {
            scope.launch {
                delay(3000L)
                if (_uiState.value.state == CharmState.SPEAKING) {
                    _uiState.value = _uiState.value.copy(
                        state = CharmState.IDLE,
                        subStatus = statusTag(),
                    )
                    scheduleIdleDisconnect()
                }
            }
        }
    }

    private fun stopSpeaking() {
        runCatching { tts?.stop() }
    }

    private fun scheduleIdleDisconnect(delayMs: Long = IDLE_DISCONNECT_MS) {
        idleDisconnectJob?.cancel()
        idleDisconnectJob = scope.launch(Dispatchers.IO) {
            delay(delayMs)
            val s = _uiState.value.state
            if (s == CharmState.IDLE || s == CharmState.ERROR) {
                disconnectInternal()
                _uiState.value = _uiState.value.copy(localIp = "")
            }
        }
    }

    private fun disconnectInternal() {
        runCatching { sseHandle?.stop() }
        sseHandle = null
        runCatching { client?.close() }
        client = null
    }

    private fun statusTag(): String {
        val dev = config?.deviceName ?: "pw3-charm"
        return if (activeTopicId.isNotEmpty()) "$dev · live" else dev
    }

    companion object {
        private const val TAG = "FleetCharm"
        private const val MAX_RECORD_MS = 60_000L
        private const val IDLE_DISCONNECT_MS = 120_000L
    }
}
