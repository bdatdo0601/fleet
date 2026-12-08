package com.fleet.charm

import android.content.Context
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.os.Build
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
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
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import nebulanet.Client
import nebulanet.Nebulanet
import nebulanet.SSEHandler
import nebulanet.StreamHandle
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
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
    NEEDS_APPROVAL,
    ERROR,
}

enum class SttMode {
    ANDROID_SPEECH,
    FLEET_WHISPER,
}

data class PendingApproval(
    val id: String,
    val toolName: String,
    val serverName: String = "",
    val summary: String = "",
    val riskLevel: String = "",
    val channelId: String = "",
    val topicId: String = "",
)

data class ChatTurn(
    val id: String,
    val role: String,
    val text: String,
    val spokenText: String = "",
    val topicId: String = "",
)

data class CharmUiState(
    val state: CharmState = CharmState.UNCONFIGURED,
    val caption: String = "Checking config...",
    val subStatus: String = "pw3-charm",
    val topicId: String = "",
    val localIp: String = "",
    val publicKeyShort: String = "",
    val pendingApproval: PendingApproval? = null,
    val sttMode: SttMode = SttMode.ANDROID_SPEECH,
    val soundEnabled: Boolean = true,
    val liveTranscript: String = "",
    val lastSpokenText: String = "",
    val speechHintsCount: Int = 0,
    val messages: List<ChatTurn> = emptyList(),
)

class CharmController(private val appContext: Context) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val prefs = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val recorder = VoiceRecorder(appContext)
    private val speechInput = OnDeviceSpeechInput(appContext)

    private val _uiState = MutableStateFlow(
        CharmUiState(
            sttMode = loadSavedSttMode(),
            soundEnabled = prefs.getBoolean(KEY_SOUND_ENABLED, true),
        ),
    )
    val uiState: StateFlow<CharmUiState> = _uiState.asStateFlow()

    private var keypair: LocalKeypair? = null
    private var config: CharmConfig? = null
    private var client: Client? = null
    private var sseHandle: StreamHandle? = null
    private var activeTopicId: String = ""
    private var streamingBuffer = StringBuilder()
    private var speechHints: List<String> = listOf("Fleet", "Charm", "Nebula", "Rex")
    private var activeSttSession: SttMode? = null

    private var recordTimeoutJob: Job? = null
    private var idleDisconnectJob: Job? = null
    private var speakJob: Job? = null
    private var pendingAutoListen = false

    private var mediaPlayer: MediaPlayer? = null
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

    private fun loadSavedSttMode(): SttMode {
        val raw = prefs.getString(KEY_STT_MODE, SttMode.ANDROID_SPEECH.name)
        return runCatching { SttMode.valueOf(raw ?: SttMode.ANDROID_SPEECH.name) }
            .getOrDefault(SttMode.ANDROID_SPEECH)
    }

    private fun initTts() {
        tts = TextToSpeech(appContext) { status ->
            if (status == TextToSpeech.SUCCESS) {
                tts?.language = Locale.US
                tts?.setSpeechRate(1.06f)
                tts?.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) {}
                    override fun onDone(utteranceId: String?) {
                        scope.launch { finishSpeaking() }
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
            pendingAutoListen = false
            _uiState.value = _uiState.value.copy(
                state = CharmState.UNCONFIGURED,
                caption = "Push charm_config.json via ADB",
                subStatus = if (keyHint.isNotEmpty()) "Key: $keyHint..." else "No config",
                publicKeyShort = keyHint,
            )
            return
        }

        _uiState.value = _uiState.value.copy(
            state = CharmState.IDLE,
            caption = "Tap mic or orb to talk",
            subStatus = cfg.deviceName,
            publicKeyShort = keyHint,
        )
        if (pendingAutoListen) {
            pendingAutoListen = false
            scope.launch {
                if (_uiState.value.state == CharmState.IDLE) {
                    startListening()
                }
            }
        }
    }

    fun requestAutoListen(hasAudioPermission: Boolean, onNeedPermission: () -> Unit) {
        if (!hasAudioPermission) {
            onNeedPermission()
            return
        }
        when (_uiState.value.state) {
            CharmState.UNCONFIGURED -> {
                if (config == null) {
                    pendingAutoListen = true
                }
            }
            CharmState.IDLE, CharmState.ERROR -> startListening()
            CharmState.SPEAKING -> {
                stopSpeaking()
                startListening()
            }
            CharmState.CONNECTING,
            CharmState.LISTENING,
            CharmState.THINKING,
            CharmState.NEEDS_APPROVAL,
            -> Unit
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
            CharmState.CONNECTING, CharmState.THINKING, CharmState.NEEDS_APPROVAL -> Unit
        }
    }

    fun toggleSttMode() {
        val next = if (_uiState.value.sttMode == SttMode.ANDROID_SPEECH) {
            SttMode.FLEET_WHISPER
        } else {
            SttMode.ANDROID_SPEECH
        }
        prefs.edit().putString(KEY_STT_MODE, next.name).apply()
        _uiState.value = _uiState.value.copy(
            sttMode = next,
            caption = if (next == SttMode.ANDROID_SPEECH) {
                "Watch Speech active"
            } else {
                "Fleet Whisper active"
            },
        )
    }

    fun toggleSound() {
        val next = !_uiState.value.soundEnabled
        prefs.edit().putBoolean(KEY_SOUND_ENABLED, next).apply()
        if (!next && _uiState.value.state == CharmState.SPEAKING) {
            stopSpeaking()
            _uiState.value = _uiState.value.copy(
                soundEnabled = false,
                state = CharmState.IDLE,
                subStatus = statusTag(),
            )
            return
        }
        _uiState.value = _uiState.value.copy(soundEnabled = next)
    }

    fun startNewConversation() {
        val current = _uiState.value.state
        if (current == CharmState.LISTENING || current == CharmState.CONNECTING) return
        stopSpeaking()
        activeTopicId = ""
        streamingBuffer.clear()
        _uiState.value = _uiState.value.copy(
            state = CharmState.IDLE,
            topicId = "",
            pendingApproval = null,
            liveTranscript = "",
            lastSpokenText = "",
            caption = "New conversation",
            subStatus = statusTag(),
        )
    }

    fun replayTurn(turn: ChatTurn) {
        val spoken = turn.spokenText.ifBlank { turn.text }.trim()
        if (spoken.isEmpty()) return
        speakReply(spoken = spoken, displayCaption = turn.text.ifBlank { spoken })
    }

    fun replayLatest() {
        val latest = _uiState.value.lastSpokenText.ifBlank { _uiState.value.caption }.trim()
        if (latest.isEmpty()) return
        speakReply(spoken = latest, displayCaption = _uiState.value.caption)
    }

    fun refreshHistory() {
        val cfg = config ?: return
        val kp = keypair ?: return
        scope.launch(Dispatchers.IO) {
            runCatching {
                val activeClient = ensureConnected(cfg, kp)
                syncConnectedContext(activeClient, cfg.channel)
            }.onFailure { err ->
                Log.w(TAG, "History refresh failed", err)
            }
        }
    }

    fun decideApproval(approve: Boolean) {
        val approval = _uiState.value.pendingApproval ?: return
        val activeClient = client
        val cfg = config
        if (activeClient == null || cfg == null) {
            _uiState.value = _uiState.value.copy(
                state = CharmState.ERROR,
                pendingApproval = null,
                caption = "Not connected",
            )
            return
        }

        val decision = if (approve) "approve" else "deny"
        _uiState.value = _uiState.value.copy(
            state = CharmState.THINKING,
            pendingApproval = null,
            caption = if (approve) "Approved" else "Denied",
            subStatus = approval.toolName.ifBlank { statusTag() },
        )

        scope.launch(Dispatchers.IO) {
            runCatching {
                activeClient.postJSON(
                    "/v1/assistant/approvals/${approval.id}/decide",
                    JSONObject().put("decision", decision).toString(),
                )
            }.onSuccess {
                refreshPendingApprovals(activeClient, cfg.channel)
            }.onFailure { err ->
                Log.e(TAG, "Approval decide failed", err)
                _uiState.value = _uiState.value.copy(
                    state = CharmState.ERROR,
                    caption = err.message?.take(80) ?: "Approval failed",
                )
            }
        }
    }

    fun onLongPress() {
        startNewConversation()
    }

    fun onForeground() {
        idleDisconnectJob?.cancel()
        if (_uiState.value.state == CharmState.UNCONFIGURED) {
            scope.launch(Dispatchers.IO) { reloadConfigInternal(keypair) }
            return
        }
        val activeClient = client
        val cfg = config
        if (activeClient != null && cfg != null && _uiState.value.state != CharmState.LISTENING) {
            scope.launch(Dispatchers.IO) {
                refreshPendingApprovals(activeClient, cfg.channel)
            }
        }
    }

    fun onBackground() {
        if (_uiState.value.state == CharmState.LISTENING) {
            recordTimeoutJob?.cancel()
            speechInput.cancel()
            recorder.cancel()
            activeSttSession = null
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                liveTranscript = "",
                caption = "Cancelled",
                subStatus = statusTag(),
            )
        }
        if (_uiState.value.state == CharmState.IDLE || _uiState.value.state == CharmState.ERROR) {
            scheduleIdleDisconnect(delayMs = 15_000L)
        }
    }

    fun shutdown() {
        recordTimeoutJob?.cancel()
        idleDisconnectJob?.cancel()
        stopSpeaking()
        speechInput.cancel()
        recorder.cancel()
        runCatching { tts?.shutdown() }
        disconnectInternal()
        scope.cancel()
    }

    private fun startListening() {
        idleDisconnectJob?.cancel()
        stopSpeaking()
        if (_uiState.value.sttMode == SttMode.ANDROID_SPEECH && speechInput.isAvailable()) {
            startAndroidSpeechListening()
            return
        }
        startWhisperRecording()
    }

    private fun startAndroidSpeechListening() {
        activeSttSession = SttMode.ANDROID_SPEECH
        _uiState.value = _uiState.value.copy(
            state = CharmState.LISTENING,
            pendingApproval = null,
            liveTranscript = "",
            caption = "Listening...",
            subStatus = "Watch STT · Tap to send",
        )

        val started = speechInput.start(
            biasingStrings = speechHints,
            onPartial = { partial ->
                if (_uiState.value.state == CharmState.LISTENING) {
                    _uiState.value = _uiState.value.copy(
                        liveTranscript = partial,
                        caption = partial,
                    )
                }
            },
            onFinal = { text ->
                recordTimeoutJob?.cancel()
                activeSttSession = null
                if (text.isBlank()) {
                    _uiState.value = _uiState.value.copy(
                        state = CharmState.IDLE,
                        liveTranscript = "",
                        caption = "Didn't catch that",
                        subStatus = statusTag(),
                    )
                } else {
                    sendTextTurn(text)
                }
            },
            onError = { errMsg ->
                recordTimeoutJob?.cancel()
                activeSttSession = null
                Log.w(TAG, "Android Speech error: $errMsg")
                _uiState.value = _uiState.value.copy(
                    state = CharmState.ERROR,
                    liveTranscript = "",
                    caption = "$errMsg · Try Mac Whisper",
                    subStatus = statusTag(),
                )
            },
        )
        if (!started) {
            startWhisperRecording()
            return
        }
        armRecordTimeout()
    }

    private fun startWhisperRecording() {
        activeSttSession = SttMode.FLEET_WHISPER
        runCatching {
            recorder.start()
        }.onFailure { err ->
            activeSttSession = null
            Log.e(TAG, "Failed to start audio recorder", err)
            _uiState.value = _uiState.value.copy(
                state = CharmState.ERROR,
                caption = "Mic unavailable",
            )
            return
        }

        _uiState.value = _uiState.value.copy(
            state = CharmState.LISTENING,
            pendingApproval = null,
            liveTranscript = "",
            caption = "Recording...",
            subStatus = "Mac Whisper · Tap to send",
        )
        armRecordTimeout()
    }

    private fun armRecordTimeout() {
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
        if (activeSttSession == SttMode.ANDROID_SPEECH) {
            _uiState.value = _uiState.value.copy(subStatus = "Finalizing...")
            speechInput.stopAndFinalize()
            return
        }

        activeSttSession = null
        val audioBytes = runCatching { recorder.stopAndReadBytes() }.getOrElse { err ->
            Log.e(TAG, "Failed to read recorded clip", err)
            _uiState.value = _uiState.value.copy(state = CharmState.ERROR, caption = "Recording failed")
            return
        }
        if (audioBytes.size < 256) {
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                caption = "Tap mic or orb to talk",
                subStatus = statusTag(),
            )
            return
        }

        val cfg = config ?: return
        val kp = keypair ?: return
        streamingBuffer.clear()
        _uiState.value = _uiState.value.copy(
            state = CharmState.CONNECTING,
            caption = if (client == null) "Connecting..." else "Sending audio...",
            subStatus = cfg.deviceName,
        )

        scope.launch(Dispatchers.IO) {
            runCatching {
                val hadClient = client != null
                val activeClient = ensureConnected(cfg, kp)
                if (!hadClient) {
                    syncConnectedContext(activeClient, cfg.channel)
                }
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
                val postResp = postAssistantMessage(activeClient, cfg, content = "", fileIds = listOf(fileId))
                handlePostedTurnResponse(postResp)
                refreshPendingApprovals(activeClient, cfg.channel)
            }.onFailure { err ->
                handleTurnFailure(err)
            }
        }
    }

    private fun sendTextTurn(transcript: String) {
        val cfg = config ?: return
        val kp = keypair ?: return
        streamingBuffer.clear()
        appendChatTurn(
            ChatTurn(
                id = "local-${System.currentTimeMillis()}",
                role = "user",
                text = transcript,
                topicId = activeTopicId,
            ),
        )
        _uiState.value = _uiState.value.copy(
            state = if (client == null) CharmState.CONNECTING else CharmState.THINKING,
            liveTranscript = "",
            caption = transcript,
            subStatus = if (client == null) "Connecting..." else "Thinking...",
        )

        scope.launch(Dispatchers.IO) {
            runCatching {
                val hadClient = client != null
                val activeClient = ensureConnected(cfg, kp)
                _uiState.value = _uiState.value.copy(
                    state = CharmState.THINKING,
                    localIp = activeClient.localIP(),
                    subStatus = "Thinking...",
                )
                if (!hadClient) {
                    syncConnectedContext(activeClient, cfg.channel)
                }
                val postResp = postAssistantMessage(activeClient, cfg, content = transcript, fileIds = emptyList())
                handlePostedTurnResponse(postResp)
                refreshPendingApprovals(activeClient, cfg.channel)
            }.onFailure { err ->
                handleTurnFailure(err)
            }
        }
    }

    private fun postAssistantMessage(
        activeClient: Client,
        cfg: CharmConfig,
        content: String,
        fileIds: List<String>,
    ): String {
        val msgBody = JSONObject()
            .put("channel", cfg.channel)
            .put("content", content)
            .put(
                "client_context",
                JSONObject()
                    .put("device", cfg.deviceName)
                    .put("timezone", TimeZone.getDefault().id)
                    .put("modality", "watch"),
            )
        if (fileIds.isNotEmpty()) {
            val arr = JSONArray()
            fileIds.forEach { arr.put(it) }
            msgBody.put("file_ids", arr)
        }
        if (activeTopicId.isNotEmpty()) {
            msgBody.put("topic_id", activeTopicId)
        }
        return activeClient.postJSON("/v1/assistant/messages", msgBody.toString())
    }

    private fun handlePostedTurnResponse(postResp: String) {
        val msgObj = JSONObject(postResp).optJSONObject("message")
        val postedTopic = msgObj?.optString("topic_id", "").orEmpty()
        if (postedTopic.isNotEmpty()) {
            activeTopicId = postedTopic
        }
        val msgId = msgObj?.optLong("id", 0L) ?: 0L
        val msgContent = msgObj?.optString("content", "").orEmpty().trim()
        if (msgId > 0L && msgContent.isNotEmpty()) {
            appendChatTurn(
                ChatTurn(
                    id = msgId.toString(),
                    role = "user",
                    text = msgContent,
                    topicId = activeTopicId,
                ),
            )
        }
        _uiState.value = _uiState.value.copy(
            state = CharmState.THINKING,
            topicId = activeTopicId,
            caption = "Thinking...",
            subStatus = statusTag(),
        )
    }

    private fun handleTurnFailure(err: Throwable) {
        Log.e(TAG, "Watch turn failed", err)
        _uiState.value = _uiState.value.copy(
            state = CharmState.ERROR,
            caption = err.message?.take(80) ?: "Send failed",
            subStatus = statusTag(),
        )
        scheduleIdleDisconnect()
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

    private fun syncConnectedContext(activeClient: Client, channel: String) {
        refreshSpeechHints(activeClient)
        refreshHistoryInternal(activeClient, channel)
    }

    private fun refreshSpeechHints(activeClient: Client) {
        val raw = runCatching { activeClient.get("/v1/assistant/speech-hints") }.getOrNull() ?: return
        val arr = runCatching { JSONObject(raw).optJSONArray("vocabulary") }.getOrNull() ?: return
        val parsed = buildList {
            for (i in 0 until arr.length()) {
                val term = arr.optString(i, "").trim()
                if (term.isNotEmpty()) add(term)
            }
        }
        if (parsed.isNotEmpty()) {
            speechHints = parsed
            _uiState.value = _uiState.value.copy(speechHintsCount = parsed.size)
        }
    }

    private fun refreshHistoryInternal(activeClient: Client, channel: String) {
        val raw = runCatching {
            activeClient.get("/v1/assistant/messages?channel=$channel&limit=25")
        }.getOrNull() ?: return
        val arr = runCatching { JSONObject(raw).optJSONArray("messages") }.getOrNull() ?: return
        val history = buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val role = obj.optString("role", "")
                if (role != "user" && role != "assistant") continue
                val content = stripSpeakTags(obj.optString("content", ""))
                if (content.isBlank()) continue
                val id = obj.optLong("id", 0L).let { if (it > 0L) it.toString() else "hist-$i" }
                add(
                    ChatTurn(
                        id = id,
                        role = role,
                        text = content,
                        topicId = obj.optString("topic_id", ""),
                    ),
                )
            }
        }
        if (history.isEmpty()) return
        scope.launch {
            val merged = mergeHistoryTurns(_uiState.value.messages, history)
            _uiState.value = _uiState.value.copy(messages = merged)
        }
    }

    private fun handleSseEvent(expectedChannel: String, eventType: String, rawData: String) {
        if (eventType == "ready" || rawData.isBlank()) return
        val ev = runCatching { JSONObject(rawData) }.getOrNull() ?: return
        val evChannel = ev.optString("channel_id", "")
        if (evChannel.isNotEmpty() && evChannel != expectedChannel) return

        val evTopic = ev.optString("topic_id", "")
        if (eventType != "approval" && eventType != "approval_decided") {
            if (activeTopicId.isNotEmpty() && evTopic.isNotEmpty() && evTopic != activeTopicId) {
                return
            }
        }

        when (eventType) {
            "run_start" -> {
                if (activeTopicId.isEmpty() && evTopic.isNotEmpty()) {
                    activeTopicId = evTopic
                }
                streamingBuffer.clear()
                scope.launch {
                    if (_uiState.value.state != CharmState.NEEDS_APPROVAL) {
                        _uiState.value = _uiState.value.copy(
                            state = CharmState.THINKING,
                            topicId = activeTopicId,
                            caption = "Thinking...",
                        )
                    }
                }
            }
            "tool_start" -> {
                val toolName = ev.optJSONObject("data")?.optString("name", "").orEmpty()
                if (toolName.isNotEmpty()) {
                    scope.launch {
                        if (_uiState.value.state != CharmState.NEEDS_APPROVAL) {
                            _uiState.value = _uiState.value.copy(
                                state = CharmState.THINKING,
                                subStatus = toolName,
                            )
                        }
                    }
                }
            }
            "delta" -> {
                val delta = ev.optJSONObject("data")?.optString("delta", "").orEmpty()
                if (delta.isNotEmpty()) {
                    streamingBuffer.append(delta)
                    val preview = stripSpeakTags(streamingBuffer.toString())
                    if (preview.isNotEmpty()) {
                        scope.launch {
                            if (_uiState.value.state != CharmState.NEEDS_APPROVAL) {
                                _uiState.value = _uiState.value.copy(
                                    state = CharmState.THINKING,
                                    caption = preview,
                                )
                            }
                        }
                    }
                }
            }
            "approval" -> {
                val aprObj = ev.optJSONObject("data") ?: return
                val apr = parseApproval(aprObj) ?: return
                if (apr.status == "pending") {
                    scope.launch { showPendingApproval(apr.approval) }
                }
            }
            "approval_decided" -> {
                val aprObj = ev.optJSONObject("data") ?: return
                val decidedId = aprObj.optString("id", "")
                scope.launch {
                    val cur = _uiState.value.pendingApproval
                    if (cur != null && (decidedId.isEmpty() || cur.id == decidedId)) {
                        _uiState.value = _uiState.value.copy(
                            pendingApproval = null,
                            state = if (_uiState.value.state == CharmState.NEEDS_APPROVAL) CharmState.THINKING else _uiState.value.state,
                            caption = "Resuming...",
                        )
                    }
                }
                val activeClient = client
                val cfg = config
                if (activeClient != null && cfg != null) {
                    scope.launch(Dispatchers.IO) {
                        refreshPendingApprovals(activeClient, cfg.channel)
                    }
                }
            }
            "message_done" -> {
                val msg = ev.optJSONObject("data") ?: return
                val role = msg.optString("role", "")
                val msgId = msg.optLong("id", 0L).let { if (it > 0L) it.toString() else "sse-${System.currentTimeMillis()}" }
                val msgTopic = msg.optString("topic_id", evTopic)
                if (role == "user") {
                    val userText = msg.optString("content", "").trim()
                    if (userText.isNotEmpty()) {
                        scope.launch {
                            appendChatTurn(ChatTurn(id = msgId, role = "user", text = userText, topicId = msgTopic))
                        }
                    }
                    return
                }
                if (role != "assistant") return

                val displayReply = stripSpeakTags(msg.optString("content", ""))
                val spokenReply = msg.optString("spoken_text", "").trim().ifEmpty { displayReply }
                if (msgTopic.isNotEmpty()) {
                    activeTopicId = msgTopic
                }
                streamingBuffer.clear()
                scope.launch {
                    if (displayReply.isNotEmpty()) {
                        appendChatTurn(
                            ChatTurn(
                                id = msgId,
                                role = "assistant",
                                text = displayReply,
                                spokenText = spokenReply,
                                topicId = activeTopicId,
                            ),
                        )
                    }
                    _uiState.value = _uiState.value.copy(lastSpokenText = spokenReply)
                    if (_uiState.value.soundEnabled) {
                        speakReply(spoken = spokenReply, displayCaption = displayReply)
                    } else {
                        _uiState.value = _uiState.value.copy(
                            state = CharmState.IDLE,
                            topicId = activeTopicId,
                            caption = displayReply.ifEmpty { "Done" },
                            subStatus = statusTag(),
                        )
                        scheduleIdleDisconnect()
                    }
                }
            }
        }
    }

    private fun refreshPendingApprovals(activeClient: Client, channel: String) {
        val raw = runCatching {
            activeClient.get("/v1/assistant/approvals?channel=$channel&status=pending&active_only=1&limit=1")
        }.getOrNull() ?: return

        val first = runCatching {
            JSONObject(raw).optJSONArray("approvals")?.optJSONObject(0)
        }.getOrNull()

        scope.launch {
            if (first == null) {
                if (_uiState.value.state == CharmState.NEEDS_APPROVAL) {
                    _uiState.value = _uiState.value.copy(
                        state = CharmState.IDLE,
                        pendingApproval = null,
                        caption = "Tap mic or orb to talk",
                        subStatus = statusTag(),
                    )
                }
                return@launch
            }
            val parsed = parseApproval(first) ?: return@launch
            if (parsed.status == "pending") {
                showPendingApproval(parsed.approval)
            }
        }
    }

    private fun showPendingApproval(approval: PendingApproval) {
        if (_uiState.value.pendingApproval?.id == approval.id && _uiState.value.state == CharmState.NEEDS_APPROVAL) {
            return
        }
        vibrateApprovalPrompt()
        val label = approval.toolName.ifBlank { approval.serverName.ifBlank { "Approval" } }
        val desc = approval.summary.ifBlank { "Approve $label?" }
        _uiState.value = _uiState.value.copy(
            state = CharmState.NEEDS_APPROVAL,
            pendingApproval = approval,
            subStatus = label,
            caption = desc,
        )
    }

    private fun vibrateApprovalPrompt() {
        runCatching {
            val effect = VibrationEffect.createWaveform(longArrayOf(0L, 65L, 75L, 95L), -1)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val mgr = appContext.getSystemService(VibratorManager::class.java)
                mgr?.defaultVibrator?.vibrate(effect)
            } else {
                @Suppress("DEPRECATION")
                appContext.getSystemService(Vibrator::class.java)?.vibrate(effect)
            }
        }
    }

    private fun speakReply(spoken: String, displayCaption: String) {
        val cleanSpoken = spoken.trim()
        val cleanDisplay = displayCaption.trim().ifEmpty { cleanSpoken }
        if (cleanSpoken.isBlank()) {
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                caption = "Done",
                subStatus = statusTag(),
            )
            scheduleIdleDisconnect()
            return
        }
        stopSpeaking()
        _uiState.value = _uiState.value.copy(
            state = CharmState.SPEAKING,
            topicId = activeTopicId,
            caption = cleanDisplay,
            lastSpokenText = cleanSpoken,
            subStatus = "Speaking · Tap to interrupt",
        )

        val activeClient = client
        if (activeClient == null) {
            speakOfflineFallback(cleanSpoken)
            return
        }

        speakJob = scope.launch(Dispatchers.IO) {
            val payload = JSONObject().put("text", cleanSpoken).toString()
            val audioBytes = runCatching { activeClient.postJSONBytes("/v1/assistant/tts", payload) }.getOrNull()
            if (!isActive) return@launch
            if (audioBytes != null && audioBytes.isNotEmpty()) {
                val started = playServerTtsAudio(audioBytes)
                if (started) return@launch
            }
            scope.launch {
                if (_uiState.value.state == CharmState.SPEAKING) {
                    speakOfflineFallback(cleanSpoken)
                }
            }
        }
    }

    private fun playServerTtsAudio(audioBytes: ByteArray): Boolean {
        return runCatching {
            val outFile = File(appContext.cacheDir, "charm_tts.mp3")
            outFile.writeBytes(audioBytes)

            val player = MediaPlayer().apply {
                setAudioAttributes(
                    AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_ASSISTANT)
                        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                        .build(),
                )
                setDataSource(outFile.absolutePath)
                setOnCompletionListener {
                    scope.launch { finishSpeaking() }
                }
                setOnErrorListener { _, _, _ ->
                    scope.launch { finishSpeaking() }
                    true
                }
                prepare()
                start()
            }
            mediaPlayer = player
            true
        }.onFailure { err ->
            Log.w(TAG, "Server TTS playback failed, falling back to Android TTS", err)
            releaseMediaPlayer()
        }.getOrDefault(false)
    }

    private fun speakOfflineFallback(reply: String) {
        if (_uiState.value.state != CharmState.SPEAKING) return
        if (ttsReady) {
            val utteranceId = UUID.randomUUID().toString()
            tts?.speak(reply, TextToSpeech.QUEUE_FLUSH, null, utteranceId)
        } else {
            scope.launch {
                delay(3000L)
                finishSpeaking()
            }
        }
    }

    private fun finishSpeaking() {
        releaseMediaPlayer()
        if (_uiState.value.state == CharmState.SPEAKING) {
            _uiState.value = _uiState.value.copy(
                state = CharmState.IDLE,
                subStatus = statusTag(),
            )
            scheduleIdleDisconnect()
        }
    }

    private fun stopSpeaking() {
        speakJob?.cancel()
        speakJob = null
        releaseMediaPlayer()
        runCatching { tts?.stop() }
    }

    private fun releaseMediaPlayer() {
        mediaPlayer?.let { player ->
            runCatching {
                if (player.isPlaying) {
                    player.stop()
                }
            }
            runCatching { player.release() }
        }
        mediaPlayer = null
    }

    private fun appendChatTurn(turn: ChatTurn) {
        val current = _uiState.value.messages.toMutableList()
        val existingIdx = current.indexOfFirst { it.id == turn.id }
        if (existingIdx >= 0) {
            current[existingIdx] = turn
        } else {
            if (turn.role == "user" && !turn.id.startsWith("local-")) {
                val localIdx = current.indexOfLast {
                    it.id.startsWith("local-") && it.role == "user" && it.text == turn.text
                }
                if (localIdx >= 0) {
                    current[localIdx] = turn
                    _uiState.value = _uiState.value.copy(messages = current.takeLast(MAX_HISTORY_TURNS))
                    return
                }
            }
            current.add(turn)
        }
        _uiState.value = _uiState.value.copy(messages = current.takeLast(MAX_HISTORY_TURNS))
    }

    private fun mergeHistoryTurns(existing: List<ChatTurn>, fetched: List<ChatTurn>): List<ChatTurn> {
        val byId = LinkedHashMap<String, ChatTurn>()
        for (t in fetched) {
            byId[t.id] = t
        }
        for (t in existing) {
            val prev = byId[t.id]
            byId[t.id] = if (prev != null && t.spokenText.isNotEmpty() && prev.spokenText.isEmpty()) {
                prev.copy(spokenText = t.spokenText)
            } else {
                prev ?: t
            }
        }
        return byId.values.toList().takeLast(MAX_HISTORY_TURNS)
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

    private fun stripSpeakTags(raw: String): String {
        return raw
            .replace(SPEAK_START_REGEX, "")
            .replace(SPEAK_END_REGEX, " ")
            .trim()
    }

    private data class ParsedApproval(val approval: PendingApproval, val status: String)

    private fun parseApproval(obj: JSONObject): ParsedApproval? {
        val id = obj.optString("id", "").trim()
        if (id.isEmpty()) return null
        val status = obj.optString("status", "pending").lowercase(Locale.US)
        val approval = PendingApproval(
            id = id,
            toolName = obj.optString("tool_name", "").ifBlank { obj.optString("server_name", "tool") },
            serverName = obj.optString("server_name", ""),
            summary = obj.optString("summary", ""),
            riskLevel = obj.optString("risk_level", ""),
            channelId = obj.optString("channel_id", ""),
            topicId = obj.optString("topic_id", ""),
        )
        return ParsedApproval(approval, status)
    }

    companion object {
        private const val TAG = "FleetCharm"
        private const val PREFS_NAME = "charm_prefs"
        private const val KEY_STT_MODE = "stt_mode"
        private const val KEY_SOUND_ENABLED = "sound_enabled"
        private const val MAX_RECORD_MS = 60_000L
        private const val IDLE_DISCONNECT_MS = 120_000L
        private const val MAX_HISTORY_TURNS = 40
        private val SPEAK_START_REGEX = Regex("(?is)<speak>")
        private val SPEAK_END_REGEX = Regex("(?is)</speak>")
    }
}
