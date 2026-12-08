package com.fleet.charm

import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.focusable
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.rotary.onRotaryScrollEvent
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlin.math.sin

@Composable
fun AvatarScreen(
    uiState: CharmUiState,
    onTap: () -> Unit,
    onLongPress: () -> Unit,
    onApprove: () -> Unit = {},
    onDeny: () -> Unit = {},
    onToggleStt: () -> Unit = {},
    onToggleSound: () -> Unit = {},
    onNewChat: () -> Unit = {},
    onReplayTurn: (ChatTurn) -> Unit = {},
    onReplayLatest: () -> Unit = {},
    onRefreshHistory: () -> Unit = {},
) {
    val pagerState = rememberPagerState(initialPage = 0, pageCount = { 2 })
    val scope = rememberCoroutineScope()

    LaunchedEffect(pagerState.currentPage) {
        if (pagerState.currentPage == 1) {
            onRefreshHistory()
        }
    }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        if (uiState.state == CharmState.NEEDS_APPROVAL && uiState.pendingApproval != null) {
            ApprovalPrompt(
                subStatus = uiState.subStatus,
                caption = uiState.caption,
                onApprove = onApprove,
                onDeny = onDeny,
            )
        } else {
            HorizontalPager(
                state = pagerState,
                modifier = Modifier.fillMaxSize(),
            ) { page ->
                if (page == 0) {
                    VoiceStagePage(
                        uiState = uiState,
                        onTapStage = onTap,
                        onLongPressStage = onLongPress,
                        onReplayLatest = onReplayLatest,
                        onOpenThread = {
                            scope.launch { pagerState.animateScrollToPage(1) }
                        },
                    )
                } else {
                    ConversationThreadPage(
                        uiState = uiState,
                        onStartTalk = {
                            scope.launch { pagerState.animateScrollToPage(0) }
                            onTap()
                        },
                        onToggleStt = onToggleStt,
                        onToggleSound = onToggleSound,
                        onNewChat = {
                            onNewChat()
                            scope.launch { pagerState.animateScrollToPage(0) }
                        },
                        onReplayTurn = onReplayTurn,
                    )
                }
            }

            PageDots(
                currentPage = pagerState.currentPage,
                modifier = Modifier
                    .align(Alignment.TopCenter)
                    .padding(top = 8.dp),
            )
        }
    }
}

@Composable
private fun PageDots(
    currentPage: Int,
    modifier: Modifier = Modifier,
) {
    Row(
        modifier = modifier,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        repeat(2) { idx ->
            val selected = idx == currentPage
            Box(
                modifier = Modifier
                    .size(if (selected) 5.dp else 4.dp)
                    .clip(CircleShape)
                    .background(if (selected) Color(0xFFE5E7EB) else Color(0xFF4B5563)),
            )
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun VoiceStagePage(
    uiState: CharmUiState,
    onTapStage: () -> Unit,
    onLongPressStage: () -> Unit,
    onReplayLatest: () -> Unit,
    onOpenThread: () -> Unit,
) {
    val captionScroll = rememberScrollState()
    val scope = rememberCoroutineScope()
    val focusRequester = remember { FocusRequester() }
    val interactionSource = remember { MutableInteractionSource() }

    LaunchedEffect(Unit) {
        runCatching { focusRequester.requestFocus() }
    }
    LaunchedEffect(uiState.caption) {
        captionScroll.scrollTo(0)
    }

    val compactOrb = uiState.caption.length > 24 &&
        (uiState.state == CharmState.SPEAKING || uiState.state == CharmState.IDLE || uiState.state == CharmState.THINKING)
    val orbSize by animateDpAsState(
        targetValue = if (compactOrb) 52.dp else 84.dp,
        animationSpec = tween(durationMillis = 240, easing = FastOutSlowInEasing),
        label = "orbSize",
    )

    Column(
        modifier = Modifier
            .fillMaxSize()
            .combinedClickable(
                interactionSource = interactionSource,
                indication = null,
                onClick = onTapStage,
                onLongClick = onLongPressStage,
            )
            .padding(start = 22.dp, end = 22.dp, top = 18.dp, bottom = 14.dp)
            .focusRequester(focusRequester)
            .focusable()
            .onRotaryScrollEvent { event ->
                scope.launch {
                    captionScroll.scrollBy(event.verticalScrollPixels)
                }
                true
            },
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text(
            text = uiState.subStatus,
            color = Color(0xFF9CA3AF),
            fontSize = 10.sp,
            fontWeight = FontWeight.Medium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )

        Spacer(modifier = Modifier.height(8.dp))

        CharmAvatar(
            state = uiState.state,
            modifier = Modifier.size(orbSize),
        )

        Spacer(modifier = Modifier.height(10.dp))

        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .clickable(
                    interactionSource = remember { MutableInteractionSource() },
                    indication = null,
                    enabled = uiState.state == CharmState.IDLE && uiState.lastSpokenText.isNotBlank(),
                    onClick = onReplayLatest,
                )
                .verticalScroll(captionScroll),
            contentAlignment = if (compactOrb) Alignment.TopCenter else Alignment.Center,
        ) {
            Text(
                text = uiState.caption,
                color = when (uiState.state) {
                    CharmState.ERROR -> Color(0xFFFCA5A5)
                    CharmState.LISTENING -> Color(0xFF67E8F9)
                    CharmState.IDLE -> Color(0xFFF3F4F6)
                    else -> Color(0xFFE5E7EB)
                },
                fontSize = 13.sp,
                lineHeight = 17.sp,
                textAlign = TextAlign.Center,
                modifier = Modifier.fillMaxWidth(),
            )
        }

        Spacer(modifier = Modifier.height(4.dp))

        val chatLabel = buildString {
            if (!uiState.soundEnabled) append("Muted · ")
            append("‹ Chat")
            if (uiState.messages.isNotEmpty()) {
                append(" (").append(uiState.messages.size).append(')')
            }
        }
        Text(
            text = chatLabel,
            color = if (!uiState.soundEnabled) Color(0xFFFCA5A5) else Color(0xFF6B7280),
            fontSize = 10.sp,
            fontWeight = FontWeight.Medium,
            modifier = Modifier
                .clip(CircleShape)
                .clickable(onClick = onOpenThread)
                .padding(horizontal = 10.dp, vertical = 4.dp),
        )
    }
}

@Composable
private fun ConversationThreadPage(
    uiState: CharmUiState,
    onStartTalk: () -> Unit,
    onToggleStt: () -> Unit,
    onToggleSound: () -> Unit,
    onNewChat: () -> Unit,
    onReplayTurn: (ChatTurn) -> Unit,
) {
    val listState = rememberLazyListState()
    val scope = rememberCoroutineScope()
    val focusRequester = remember { FocusRequester() }

    LaunchedEffect(Unit) {
        runCatching { focusRequester.requestFocus() }
    }
    LaunchedEffect(uiState.messages.size) {
        if (uiState.messages.isNotEmpty()) {
            listState.animateScrollToItem(uiState.messages.lastIndex)
        }
    }

    LazyColumn(
        state = listState,
        modifier = Modifier
            .fillMaxSize()
            .focusRequester(focusRequester)
            .focusable()
            .onRotaryScrollEvent { event ->
                scope.launch {
                    listState.scrollBy(event.verticalScrollPixels)
                }
                true
            },
        contentPadding = PaddingValues(start = 22.dp, end = 22.dp, top = 30.dp, bottom = 42.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        if (uiState.messages.isEmpty()) {
            item(key = "empty") {
                Text(
                    text = "No messages yet",
                    color = Color(0xFF9CA3AF),
                    fontSize = 12.sp,
                    textAlign = TextAlign.Center,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = 18.dp),
                )
            }
        } else {
            items(uiState.messages, key = { it.id }) { turn ->
                if (turn.role == "user") {
                    Column(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalAlignment = Alignment.End,
                    ) {
                        Text(
                            text = "You",
                            color = Color(0xFF38BDF8),
                            fontSize = 9.sp,
                            fontWeight = FontWeight.SemiBold,
                        )
                        Text(
                            text = turn.text,
                            color = Color(0xFFE0F2FE),
                            fontSize = 12.sp,
                            lineHeight = 16.sp,
                            textAlign = TextAlign.End,
                        )
                    }
                } else {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(10.dp))
                            .clickable { onReplayTurn(turn) }
                            .padding(vertical = 3.dp),
                        verticalAlignment = Alignment.Top,
                    ) {
                        Box(
                            modifier = Modifier
                                .padding(top = 3.dp)
                                .width(3.dp)
                                .height(16.dp)
                                .clip(CircleShape)
                                .background(Color(0xFFE65239)),
                        )
                        Spacer(modifier = Modifier.width(8.dp))
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = "Fleet ▶",
                                color = Color(0xFF9CA3AF),
                                fontSize = 9.sp,
                                fontWeight = FontWeight.SemiBold,
                            )
                            Text(
                                text = turn.text,
                                color = Color(0xFFF3F4F6),
                                fontSize = 12.sp,
                                lineHeight = 16.sp,
                            )
                        }
                    }
                }
            }
        }

        item(key = "controls") {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = 6.dp),
                verticalArrangement = Arrangement.spacedBy(7.dp),
            ) {
                WearControlChip(
                    label = if (uiState.state == CharmState.LISTENING) "Listening..." else "Talk Now",
                    accent = true,
                    onClick = onStartTalk,
                )
                WearControlChip(
                    label = if (uiState.soundEnabled) "Sound: On" else "Sound: Muted",
                    accent = uiState.soundEnabled,
                    onClick = onToggleSound,
                )
                WearControlChip(
                    label = if (uiState.sttMode == SttMode.FLEET_WHISPER) "Input: Mac Whisper" else "Input: Watch STT",
                    accent = false,
                    onClick = onToggleStt,
                )
                WearControlChip(
                    label = "New Chat",
                    accent = false,
                    onClick = onNewChat,
                )
            }
        }
    }
}

@Composable
private fun WearControlChip(
    label: String,
    accent: Boolean,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(38.dp)
            .clip(CircleShape)
            .background(if (accent) Color(0xFF143142) else Color(0xFF17191E))
            .border(
                width = 1.dp,
                color = if (accent) Color(0xFF38BDF8) else Color(0xFF2E323B),
                shape = CircleShape,
            )
            .clickable(onClick = onClick)
            .padding(horizontal = 14.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            color = if (accent) Color(0xFFBAE6FD) else Color(0xFFE5E7EB),
            fontSize = 12.sp,
            fontWeight = FontWeight.Medium,
            maxLines = 1,
        )
    }
}

@Composable
private fun ApprovalPrompt(
    subStatus: String,
    caption: String,
    onApprove: () -> Unit,
    onDeny: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(horizontal = 22.dp, vertical = 18.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        CharmAvatar(
            state = CharmState.NEEDS_APPROVAL,
            modifier = Modifier.size(52.dp),
        )
        Spacer(modifier = Modifier.height(6.dp))
        Text(
            text = subStatus,
            color = Color(0xFFFBBF24),
            fontSize = 11.sp,
            fontWeight = FontWeight.SemiBold,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Spacer(modifier = Modifier.height(4.dp))
        Text(
            text = caption,
            color = Color(0xFFE5E7EB),
            fontSize = 12.sp,
            lineHeight = 15.sp,
            textAlign = TextAlign.Center,
            maxLines = 3,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.fillMaxWidth(0.92f),
        )
        Spacer(modifier = Modifier.height(10.dp))
        Row(
            horizontalArrangement = Arrangement.spacedBy(22.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Box(
                modifier = Modifier
                    .size(48.dp)
                    .clip(CircleShape)
                    .background(Color(0xFF3F1D1D))
                    .border(1.5.dp, Color(0xFFEF4444), CircleShape)
                    .clickable(onClick = onDeny),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = "✕",
                    color = Color(0xFFFCA5A5),
                    fontSize = 18.sp,
                    fontWeight = FontWeight.Bold,
                )
            }
            Box(
                modifier = Modifier
                    .size(48.dp)
                    .clip(CircleShape)
                    .background(Color(0xFF143825))
                    .border(1.5.dp, Color(0xFF22C55E), CircleShape)
                    .clickable(onClick = onApprove),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = "✓",
                    color = Color(0xFF86EFAC),
                    fontSize = 20.sp,
                    fontWeight = FontWeight.Bold,
                )
            }
        }
    }
}

@Composable
private fun CharmAvatar(
    state: CharmState,
    modifier: Modifier = Modifier,
) {
    val infinite = rememberInfiniteTransition(label = "avatar")
    val pulse by infinite.animateFloat(
        initialValue = 0f,
        targetValue = 1f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 900, easing = FastOutSlowInEasing),
            repeatMode = RepeatMode.Reverse,
        ),
        label = "pulse",
    )
    val spin by infinite.animateFloat(
        initialValue = 0f,
        targetValue = 360f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1400, easing = LinearEasing),
            repeatMode = RepeatMode.Restart,
        ),
        label = "spin",
    )

    var blinking by remember { mutableStateOf(false) }
    LaunchedEffect(state) {
        blinking = false
        while (state == CharmState.IDLE || state == CharmState.UNCONFIGURED) {
            delay(3600L)
            blinking = true
            delay(130L)
            blinking = false
        }
    }
    val eyeOpenScale by animateFloatAsState(
        targetValue = if (blinking) 0.15f else 1f,
        animationSpec = tween(durationMillis = 90),
        label = "blink",
    )

    val ringColor = when (state) {
        CharmState.UNCONFIGURED -> Color(0xFF374151)
        CharmState.IDLE -> Color(0xFF3F3F46)
        CharmState.CONNECTING -> Color(0xFF38BDF8)
        CharmState.LISTENING -> Color(0xFF22D3EE)
        CharmState.THINKING -> Color(0xFFF59E0B)
        CharmState.SPEAKING -> Color(0xFFE65239)
        CharmState.NEEDS_APPROVAL -> Color(0xFFFBBF24)
        CharmState.ERROR -> Color(0xFFEF4444)
    }

    Canvas(modifier = modifier) {
        val cx = size.width / 2f
        val cy = size.height / 2f
        val baseRadius = size.minDimension * 0.44f
        val ringStroke = size.minDimension * 0.045f

        when (state) {
            CharmState.THINKING, CharmState.CONNECTING -> {
                drawCircle(
                    color = ringColor.copy(alpha = 0.2f),
                    radius = baseRadius,
                    center = Offset(cx, cy),
                    style = Stroke(width = ringStroke),
                )
                drawArc(
                    color = ringColor,
                    startAngle = spin,
                    sweepAngle = 110f,
                    useCenter = false,
                    topLeft = Offset(cx - baseRadius, cy - baseRadius),
                    size = Size(baseRadius * 2f, baseRadius * 2f),
                    style = Stroke(width = ringStroke, cap = StrokeCap.Round),
                )
            }
            CharmState.LISTENING, CharmState.SPEAKING, CharmState.NEEDS_APPROVAL -> {
                val expand = 1f + pulse * 0.08f
                drawCircle(
                    color = ringColor.copy(alpha = 0.28f + 0.45f * pulse),
                    radius = baseRadius * expand,
                    center = Offset(cx, cy),
                    style = Stroke(width = ringStroke * (1f + 0.35f * pulse)),
                )
            }
            else -> {
                drawCircle(
                    color = ringColor,
                    radius = baseRadius,
                    center = Offset(cx, cy),
                    style = Stroke(width = ringStroke * 0.8f),
                )
            }
        }

        val eyeColor = when (state) {
            CharmState.UNCONFIGURED -> Color(0xFF9CA3AF)
            CharmState.ERROR -> Color(0xFFFCA5A5)
            CharmState.NEEDS_APPROVAL -> Color(0xFFFEF08A)
            else -> Color(0xFFFAFAFA)
        }
        val eyeOffsetX = baseRadius * 0.34f
        val eyeOffsetY = -baseRadius * 0.12f + if (state == CharmState.THINKING) {
            -baseRadius * 0.06f
        } else {
            0f
        }
        val eyeWidth = baseRadius * 0.16f
        val eyeHeight = baseRadius * (when (state) {
            CharmState.LISTENING -> 0.30f
            CharmState.THINKING -> 0.16f
            CharmState.ERROR -> 0.08f
            else -> 0.24f * eyeOpenScale
        })

        for (side in listOf(-1f, 1f)) {
            val ex = cx + side * eyeOffsetX - eyeWidth / 2f + if (state == CharmState.THINKING) {
                (pulse - 0.5f) * baseRadius * 0.1f
            } else {
                0f
            }
            val ey = cy + eyeOffsetY - eyeHeight / 2f
            drawRoundRect(
                color = eyeColor,
                topLeft = Offset(ex, ey),
                size = Size(eyeWidth, eyeHeight.coerceAtLeast(3f)),
                cornerRadius = CornerRadius(eyeWidth / 2f, eyeWidth / 2f),
            )
        }

        val mouthY = cy + baseRadius * 0.28f
        val mouthWidth = baseRadius * 0.44f
        when (state) {
            CharmState.SPEAKING, CharmState.LISTENING -> {
                val amp = baseRadius * (0.06f + 0.12f * kotlin.math.abs(sin(pulse * Math.PI)).toFloat())
                drawRoundRect(
                    color = ringColor,
                    topLeft = Offset(cx - mouthWidth / 2f, mouthY - amp / 2f),
                    size = Size(mouthWidth, amp.coerceAtLeast(4f)),
                    cornerRadius = CornerRadius(amp, amp),
                )
            }
            CharmState.IDLE, CharmState.NEEDS_APPROVAL -> {
                drawArc(
                    color = if (state == CharmState.NEEDS_APPROVAL) Color(0xFFFBBF24) else Color(0xFF9CA3AF),
                    startAngle = 20f,
                    sweepAngle = 140f,
                    useCenter = false,
                    topLeft = Offset(cx - mouthWidth / 2f, mouthY - baseRadius * 0.12f),
                    size = Size(mouthWidth, baseRadius * 0.22f),
                    style = Stroke(width = ringStroke * 0.7f, cap = StrokeCap.Round),
                )
            }
            else -> Unit
        }
    }
}
