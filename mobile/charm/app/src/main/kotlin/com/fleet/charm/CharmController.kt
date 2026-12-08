package com.fleet.charm

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.MediaPlayer
import android.os.Build
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Log
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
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
import java.util.concurrent.atomic.AtomicLong
import kotlin.coroutines.resume

enum class CharmState {
    UNCONFIGURED,
    IDLE,
    CONNECTING,
    LISTENING,
    THINKING,
    SPEAKING,
    ERROR,
}

enum class SttMode {
    FLEET_WHISPER,
    ANDROID_SPEECH,
}

data class PendingApproval(
    val id: String,
    val toolName: String,
    val serverName: String = "",
    val summary: String = "",
    val riskLevel: String = "",
    val channelId: String = "",
    val topicId: String = "",
    val argsPreview: String = "",
)

data class ChatTurn(
    val id: String,
    val role: String,
    val text: String,
    val spokenText: String = "",
    val topicId: String = "",
    val serverId: Long = Long.MAX_VALUE,
    val orderKey: Long = 0L,
)

data class CharmUiState(
    val state: CharmState = CharmState.UNCONFIGURED,
    val caption: String = "Checking config...",
    val subStatus: String = "pw3-charm",
    val topicId: String = "",
    val localIp: String = "",
    val publicKeyShort: String = "",
    val pendingApprovals: List<PendingApproval> = emptyList(),
    val approvalsLoading: Boolean = false,
    val approvalNoticeSeq: Int = 0,
    val sttMode: SttMode = SttMode.FLEET_WHISPER,
    val soundEnabled: Boolean = true,
    val liveTranscript: String = "",
    val lastSpokenText: String = "",
    val speechHintsCount: Int = 0,
    val messages: List<ChatTurn> = emptyList(),
)

class CharmController(private val appContext: Context) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val prefs = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val audioManager = appContext.getSystemService(AudioManager::class.java)
    private val recorder = VoiceRecorder(appContext)
    private val speechInput = OnDeviceSpeechInput(appContext)
    private val orderSeq = AtomicLong(1L)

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
    private var audioFocusReq: AudioFocusRequest? = null
    private var tts: TextToSpeech? = null
    private var ttsReady = false

    private val speechAudioAttributes: AudioAttributes = AudioAttributes.Builder()
        .setUsage(AudioAttributes.USAGE_MEDIA)
        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
        .build()

    init {
        initTts()
        scope.launch(Dispatchers.IO) {
            val kp = runCatching { CharmConfigStore.ensureKeypair(appContext) }.getOrNull()
            keypair = kp
            reloadConfigInternal(kp)
        }
    }

    private fun loadSavedSttMode(): SttMode {
        val raw = prefs.getString(KEY_STT_MODE, SttMode.FLEET_WHISPER.name)
        return runCatching { SttMode.valueOf(raw ?: SttMode.FLEET_WHISPER.name) }
            .getOrDefault(SttMode.FLEET_WHISPER)
    }

    private fun initTts() {
        tts = TextToSpeech(appContext) { status ->
            if (status == TextToSpeech.SUCCESS) {
                val engine = tts
                engine?.setAudioAttributes(speechAudioAttributes)
                engine?.language = Locale.US
                engine?.setSpeechRate(1.04f)
                engine?.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) {}
                    override fun onDone(utteranceId: String?) {
                        scope.launch { finishSpeaking() }
                    }

                    @Deprecated("Deprecated in Java")
                    override fun onError(utteranceId: String?) {
                        Log.w(TAG, "Android TTS error (legacy) for $utteranceId")
                        onDone(utteranceId)
                    }

                    override fun onError(utteranceId: String?, errorCode: Int) {
                        Log.w(TAG, "Android TTS error code=$errorCode for $utteranceId")
                        onDone(utteranceId)
                    }
                })
                ttsReady = true
                Log.i(TAG, "Android TextToSpeech ready")
            } else {
                Log.w(TAG, "Android TextToSpeech init failed: status=$status")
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
            caption = "Tap orb to talk",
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
            // Prevent accidental butter-finger single-tap from cutting off recording early.
            CharmState.LISTENING -> Unit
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

    fun finishListeningAndSend() {
        if (_uiState.value.state == CharmState.LISTENING) {
            stopListeningAndSend()
        }
    }

    fun cancelListening() {
        if (_uiState.value.state != CharmState.LISTENING) return
        recordTimeoutJob?.cancel()
        speechInput.cancel()
        recorder.cancel()
        activeSttSession = null
        _uiState.value = _uiState.value.copy(
            state = CharmState.IDLE,
            liveTranscript = "",
            caption = "Recording cancelled",
            subStatus = statusTag(),
        )
    }

    fun toggleSttMode() {
        val next = if (_uiState.value.sttMode == SttMode.FLEET_WHISPER) {
            SttMode.ANDROID_SPEECH
        } else {
            SttMode.FLEET_WHISPER
        }
        prefs.edit().putString(KEY_STT_MODE, next.name).apply()
        _uiState.value = _uiState.value.copy(
            sttMode = next,
            caption = if (next == SttMode.FLEET_WHISPER) {
                "Mac Whisper · Tap orb to talk"
            } else {
                "Watch STT · Tap orb to talk"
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

    fun refreshApprovals() {
        val cfg = config ?: return
        val kp = keypair ?: return
        _uiState.value = _uiState.value.copy(approvalsLoading = true)
        scope.launch(Dispatchers.IO) {
            runCatching {
                val activeClient = ensureConnected(cfg, kp)
                refreshPendingApprovals(activeClient)
            }.onFailure { err ->
                Log.w(TAG, "Approval refresh failed", err)
                _uiState.value = _uiState.value.copy(approvalsLoading = false)
            }
        }
    }

    fun decideApproval(approvalId: String, approve: Boolean) {
        val activeClient = client
        val cfg = config
        if (activeClient == null || cfg == null) {
            refreshApprovals()
            return
        }

        val decision = if (approve) "approve" else "deny"
        val remaining = _uiState.value.pendingApprovals.filterNot { it.id == approvalId }
        _uiState.value = _uiState.value.copy(
            pendingApprovals = remaining,
            subStatus = if (approve) "Approved" else "Denied",
        )

        scope.launch(Dispatchers.IO) {
            runCatching {
                activeClient.postJSON(
                    "/v1/assistant/approvals/$approvalId/decide",
                    JSONObject().put("decision", decision).toString(),
                )
            }.onSuccess {
                refreshPendingApprovals(activeClient)
            }.onFailure { err ->
                Log.e(TAG, "Approval decide failed", err)
                refreshPendingApprovals(activeClient)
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
        if (activeClient != null && _uiState.value.state != CharmState.LISTENING) {
            scope.launch(Dispatchers.IO) {
                refreshPendingApprovals(activeClient)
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
            liveTranscript = "",
            caption = "Listening... Tap Send when done",
            subStatus = "Watch STT",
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
                    caption = errMsg,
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
            liveTranscript = "",
            caption = "Tap Send or double-tap orb",
            subStatus = "Recording · Mac Whisper",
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
                caption = "Tap orb to talk",
                subStatus = statusTag(),
            )
            return
        }

        val cfg = config ?: return
        val kp = keypair ?: return
        streamingBuffer.clear()
        appendChatTurn(
            ChatTurn(
                id = "local-voice-${orderSeq.getAndIncrement()}",
                role = "user",
                text = "Voice note",
                topicId = activeTopicId,
                serverId = Long.MAX_VALUE,
                orderKey = orderSeq.getAndIncrement(),
            ),
        )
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
                    caption = "Transcribing on Mac...",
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
                refreshPendingApprovals(activeClient)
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
                id = "local-${orderSeq.getAndIncrement()}",
                role = "user",
                text = transcript,
                topicId = activeTopicId,
                serverId = Long.MAX_VALUE,
                orderKey = orderSeq.getAndIncrement(),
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
                refreshPendingApprovals(activeClient)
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
        if (msgId > 0L) {
            appendChatTurn(
                ChatTurn(
                    id = msgId.toString(),
                    role = "user",
                    text = msgContent.ifEmpty { "Voice note" },
                    topicId = activeTopicId,
                    serverId = msgId,
                    orderKey = orderSeq.getAndIncrement(),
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
        refreshPendingApprovals(activeClient)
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
        val query = buildString {
            append("/v1/assistant/messages?channel=").append(channel).append("&limit=25")
            if (activeTopicId.isNotEmpty()) {
                append("&topic_id=").append(activeTopicId)
            }
        }
        val raw = runCatching { activeClient.get(query) }.getOrNull() ?: return
        val arr = runCatching { JSONObject(raw).optJSONArray("messages") }.getOrNull() ?: return
        val history = buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val role = obj.optString("role", "")
                if (role != "user" && role != "assistant") continue
                val content = stripSpeakTags(obj.optString("content", ""))
                if (content.isBlank()) continue
                val numId = obj.optLong("id", 0L)
                val id = if (numId > 0L) numId.toString() else "hist-$i"
                add(
                    ChatTurn(
                        id = id,
                        role = role,
                        text = content,
                        topicId = obj.optString("topic_id", ""),
                        serverId = if (numId > 0L) numId else i.toLong(),
                        orderKey = i.toLong(),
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

        when (eventType) {
            "approval" -> {
                val aprObj = ev.optJSONObject("data") ?: return
                val apr = parseApproval(aprObj) ?: return
                if (apr.status == "pending") {
                    scope.launch { addPendingApproval(apr.approval) }
                }
                return
            }
            "approval_decided" -> {
                val aprObj = ev.optJSONObject("data") ?: return
                val decidedId = aprObj.optString("id", "")
                scope.launch {
                    if (decidedId.isNotEmpty()) {
                        val updated = _uiState.value.pendingApprovals.filterNot { it.id == decidedId }
                        _uiState.value = _uiState.value.copy(pendingApprovals = updated)
                    }
                }
                client?.let { active ->
                    scope.launch(Dispatchers.IO) {
                        refreshPendingApprovals(active)
                    }
                }
                return
            }
        }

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
                    val preview = stripSpeakTags(streamingBuffer.toString())
                    if (preview.isNotEmpty()) {
                        scope.launch {
                            _uiState.value = _uiState.value.copy(
                                state = CharmState.THINKING,
                                caption = preview,
                            )
                        }
                    }
                }
            }
            "message_done" -> {
                val msg = ev.optJSONObject("data") ?: return
                val role = msg.optString("role", "")
                val numId = msg.optLong("id", 0L)
                val msgId = if (numId > 0L) numId.toString() else "sse-${orderSeq.getAndIncrement()}"
                val msgTopic = msg.optString("topic_id", evTopic)
                if (role == "user") {
                    val userText = msg.optString("content", "").trim()
                    if (userText.isNotEmpty()) {
                        scope.launch {
                            appendChatTurn(
                                ChatTurn(
                                    id = msgId,
                                    role = "user",
                                    text = userText,
                                    topicId = msgTopic,
                                    serverId = if (numId > 0L) numId else Long.MAX_VALUE - 1L,
                                    orderKey = orderSeq.getAndIncrement(),
                                ),
                            )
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
                                serverId = if (numId > 0L) numId else Long.MAX_VALUE - 1L,
                                orderKey = orderSeq.getAndIncrement(),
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
                    client?.let { active ->
                        config?.let { cfg ->
                            scope.launch(Dispatchers.IO) {
                                refreshHistoryInternal(active, cfg.channel)
                            }
                        }
                    }
                }
            }
        }
    }

    private fun refreshPendingApprovals(activeClient: Client) {
        val raw = runCatching {
            activeClient.get("/v1/assistant/approvals?status=pending&active_only=1&limit=20")
        }.getOrNull()

        if (raw == null) {
            scope.launch { _uiState.value = _uiState.value.copy(approvalsLoading = false) }
            return
        }

        val parsedList = buildList {
            val arr = runCatching { JSONObject(raw).optJSONArray("approvals") }.getOrNull()
            if (arr != null) {
                for (i in 0 until arr.length()) {
                    val obj = arr.optJSONObject(i) ?: continue
                    val parsed = parseApproval(obj) ?: continue
                    if (parsed.status == "pending") {
                        add(parsed.approval)
                    }
                }
            }
        }

        scope.launch {
            val prevIds = _uiState.value.pendingApprovals.map { it.id }.toSet()
            val hasNew = parsedList.any { it.id !in prevIds }
            if (hasNew) {
                vibrateApprovalPrompt()
            }
            _uiState.value = _uiState.value.copy(
                pendingApprovals = parsedList,
                approvalsLoading = false,
                approvalNoticeSeq = if (hasNew) _uiState.value.approvalNoticeSeq + 1 else _uiState.value.approvalNoticeSeq,
            )
        }
    }

    private fun addPendingApproval(approval: PendingApproval) {
        val cur = _uiState.value.pendingApprovals
        if (cur.any { it.id == approval.id }) return
        vibrateApprovalPrompt()
        _uiState.value = _uiState.value.copy(
            pendingApprovals = listOf(approval) + cur,
            approvalNoticeSeq = _uiState.value.approvalNoticeSeq + 1,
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
        requestSpeechAudioFocus()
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

        val chunks = splitSpokenSentences(cleanSpoken, MAX_TTS_CHUNK_CHARS)
        speakJob = scope.launch {
            try {
                val prefetched = ArrayList<Deferred<ByteArray?>>(chunks.size)
                for (chunk in chunks) {
                    prefetched.add(
                        async(Dispatchers.IO) {
                            fetchServerTtsChunk(activeClient, chunk)
                        },
                    )
                }

                for (idx in chunks.indices) {
                    if (!isActive) return@launch
                    val bytes = prefetched[idx].await()
                    if (bytes == null || bytes.isEmpty()) {
                        val remaining = chunks.subList(idx, chunks.size).joinToString(" ")
                        Log.i(TAG, "Server TTS unavailable for chunk $idx, using Android TTS")
                        speakOfflineFallback(remaining)
                        return@launch
                    }
                    val played = withContext(Dispatchers.IO) {
                        playAudioBytesSuspend(bytes, idx)
                    }
                    if (!played) {
                        val remaining = chunks.subList(idx, chunks.size).joinToString(" ")
                        Log.w(TAG, "MediaPlayer failed for chunk $idx, using Android TTS")
                        speakOfflineFallback(remaining)
                        return@launch
                    }
                }
                finishSpeaking()
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                Log.w(TAG, "Streaming TTS playback failed, falling back to Android TTS", err)
                if (_uiState.value.state == CharmState.SPEAKING) {
                    speakOfflineFallback(cleanSpoken)
                }
            }
        }
    }

    private fun fetchServerTtsChunk(activeClient: Client, text: String): ByteArray? {
        val payload = JSONObject().put("text", text).toString()
        return runCatching { activeClient.postJSONBytes("/v1/assistant/tts", payload) }
            .onFailure { err -> Log.w(TAG, "POST /v1/assistant/tts failed: ${err.message}") }
            .getOrNull()
    }

    private suspend fun playAudioBytesSuspend(audioBytes: ByteArray, chunkIndex: Int): Boolean {
        val outFile = File(appContext.cacheDir, "charm_tts_${chunkIndex % 2}.mp3")
        outFile.writeBytes(audioBytes)
        return suspendCancellableCoroutine { cont ->
            val player = MediaPlayer()
            mediaPlayer = player
            cont.invokeOnCancellation {
                runCatching {
                    if (player.isPlaying) {
                        player.stop()
                    }
                }
                runCatching { player.release() }
                if (mediaPlayer === player) {
                    mediaPlayer = null
                }
            }
            runCatching {
                player.setAudioAttributes(speechAudioAttributes)
                player.setDataSource(outFile.absolutePath)
                player.setOnCompletionListener {
                    runCatching { player.release() }
                    if (mediaPlayer === player) {
                        mediaPlayer = null
                    }
                    if (cont.isActive) cont.resume(true)
                }
                player.setOnErrorListener { _, what, extra ->
                    Log.w(TAG, "MediaPlayer error what=$what extra=$extra")
                    runCatching { player.release() }
                    if (mediaPlayer === player) {
                        mediaPlayer = null
                    }
                    if (cont.isActive) cont.resume(false)
                    true
                }
                player.prepare()
                player.start()
            }.onFailure { err ->
                Log.w(TAG, "MediaPlayer prepare/start failed", err)
                runCatching { player.release() }
                if (mediaPlayer === player) {
                    mediaPlayer = null
                }
                if (cont.isActive) cont.resume(false)
            }
        }
    }

    private fun speakOfflineFallback(reply: String) {
        if (_uiState.value.state != CharmState.SPEAKING) return
        if (ttsReady) {
            val utteranceId = UUID.randomUUID().toString()
            Log.i(TAG, "Speaking via Android TextToSpeech (${reply.length} chars)")
            val res = tts?.speak(reply, TextToSpeech.QUEUE_FLUSH, null, utteranceId)
            if (res == TextToSpeech.SUCCESS) {
                return
            }
            Log.w(TAG, "Android TextToSpeech.speak returned $res")
        } else {
            Log.w(TAG, "Android TextToSpeech not ready")
        }
        scope.launch {
            delay(2500L)
            finishSpeaking()
        }
    }

    private fun finishSpeaking() {
        releaseMediaPlayer()
        abandonSpeechAudioFocus()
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
        abandonSpeechAudioFocus()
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

    private fun requestSpeechAudioFocus() {
        val mgr = audioManager ?: return
        runCatching {
            val req = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                .setAudioAttributes(speechAudioAttributes)
                .build()
            audioFocusReq = req
            mgr.requestAudioFocus(req)
        }
    }

    private fun abandonSpeechAudioFocus() {
        val mgr = audioManager ?: return
        val req = audioFocusReq ?: return
        audioFocusReq = null
        runCatching { mgr.abandonAudioFocusRequest(req) }
    }

    private fun appendChatTurn(turn: ChatTurn) {
        val current = _uiState.value.messages.toMutableList()
        val existingIdx = current.indexOfFirst { it.id == turn.id }
        if (existingIdx >= 0) {
            val old = current[existingIdx]
            current[existingIdx] = turn.copy(
                spokenText = turn.spokenText.ifEmpty { old.spokenText },
                serverId = minOf(turn.serverId, old.serverId),
                orderKey = if (old.orderKey > 0L) old.orderKey else turn.orderKey,
            )
        } else {
            if (turn.role == "user" && !turn.id.startsWith("local-")) {
                val localIdx = current.indexOfFirst {
                    it.id.startsWith("local-") && it.role == "user"
                }
                if (localIdx >= 0) {
                    current[localIdx] = turn
                    _uiState.value = _uiState.value.copy(
                        messages = current.sortedWith(TURN_COMPARATOR).takeLast(MAX_HISTORY_TURNS),
                    )
                    return
                }
            }
            current.add(turn)
        }
        _uiState.value = _uiState.value.copy(
            messages = current.sortedWith(TURN_COMPARATOR).takeLast(MAX_HISTORY_TURNS),
        )
    }

    private fun mergeHistoryTurns(existing: List<ChatTurn>, fetched: List<ChatTurn>): List<ChatTurn> {
        val byId = LinkedHashMap<String, ChatTurn>()
        for (t in fetched) {
            byId[t.id] = t
        }
        for (t in existing) {
            if (t.id.startsWith("local-") && fetched.any { it.role == "user" && it.text == t.text }) {
                continue
            }
            val prev = byId[t.id]
            byId[t.id] = if (prev != null) {
                prev.copy(spokenText = prev.spokenText.ifEmpty { t.spokenText })
            } else {
                t
            }
        }
        return byId.values.sortedWith(TURN_COMPARATOR).takeLast(MAX_HISTORY_TURNS)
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

    private fun splitSpokenSentences(text: String, maxChunkChars: Int): List<String> {
        val parts = SENTENCE_SPLIT_REGEX.split(text.trim())
            .map { it.trim() }
            .filter { it.isNotEmpty() }
        if (parts.isEmpty()) return listOf(text)
        val out = ArrayList<String>()
        val cur = StringBuilder()
        for (part in parts) {
            if (cur.isNotEmpty() && cur.length + 1 + part.length > maxChunkChars) {
                out.add(cur.toString())
                cur.clear()
            }
            if (cur.isNotEmpty()) cur.append(' ')
            cur.append(part)
        }
        if (cur.isNotEmpty()) {
            out.add(cur.toString())
        }
        return out
    }

    private data class ParsedApproval(val approval: PendingApproval, val status: String)

    private fun parseApproval(obj: JSONObject): ParsedApproval? {
        val id = obj.optString("id", "").trim()
        if (id.isEmpty()) return null
        val status = obj.optString("status", "pending").lowercase(Locale.US)
        val rawArgs = obj.optString("args_json", "").trim()
        val argsPreview = if (rawArgs.isNotEmpty() && rawArgs != "{}" && rawArgs != "null") {
            rawArgs.replace('\n', ' ').take(100)
        } else {
            ""
        }
        val approval = PendingApproval(
            id = id,
            toolName = obj.optString("tool_name", "").ifBlank { obj.optString("server_name", "tool") },
            serverName = obj.optString("server_name", ""),
            summary = obj.optString("summary", ""),
            riskLevel = obj.optString("risk_level", ""),
            channelId = obj.optString("channel_id", ""),
            topicId = obj.optString("topic_id", ""),
            argsPreview = argsPreview,
        )
        return ParsedApproval(approval, status)
    }

    companion object {
        private const val TAG = "FleetCharm"
        private const val PREFS_NAME = "charm_prefs"
        private const val KEY_STT_MODE = "stt_mode_v2"
        private const val KEY_SOUND_ENABLED = "sound_enabled_v2"
        private const val MAX_RECORD_MS = 120_000L
        private const val IDLE_DISCONNECT_MS = 120_000L
        private const val MAX_HISTORY_TURNS = 40
        private const val MAX_TTS_CHUNK_CHARS = 180
        private val SPEAK_START_REGEX = Regex("(?is)<speak>")
        private val SPEAK_END_REGEX = Regex("(?is)</speak>")
        private val SENTENCE_SPLIT_REGEX = Regex("(?<=[.!?])\\s+")
        private val TURN_COMPARATOR = compareBy<ChatTurn>({ it.serverId }, { it.orderKey })
    }
}
