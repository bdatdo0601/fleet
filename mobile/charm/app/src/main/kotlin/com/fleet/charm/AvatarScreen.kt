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
import androidx.compose.ui.text.font.FontFamily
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
    onFinishListening: () -> Unit = {},
    onCancelListening: () -> Unit = {},
    onApprove: (String) -> Unit = {},
    onDeny: (String) -> Unit = {},
    onRefreshApprovals: () -> Unit = {},
    onToggleStt: () -> Unit = {},
    onToggleSound: () -> Unit = {},
    onNewChat: () -> Unit = {},
    onReplayTurn: (ChatTurn) -> Unit = {},
    onReplayLatest: () -> Unit = {},
    onRefreshHistory: () -> Unit = {},
) {
    val pagerState = rememberPagerState(initialPage = 0, pageCount = { 3 })
    val scope = rememberCoroutineScope()

    LaunchedEffect(pagerState.currentPage) {
        when (pagerState.currentPage) {
            1 -> onRefreshApprovals()
            2 -> onRefreshHistory()
        }
    }

    LaunchedEffect(uiState.approvalNoticeSeq) {
        if (uiState.approvalNoticeSeq > 0 && uiState.state == CharmState.THINKING && pagerState.currentPage == 0) {
            pagerState.animateScrollToPage(1)
        }
    }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        HorizontalPager(
            state = pagerState,
            modifier = Modifier.fillMaxSize(),
        ) { page ->
            when (page) {
                0 -> VoiceStagePage(
                    uiState = uiState,
                    onTapStage = onTap,
                    onLongPressStage = onLongPress,
                    onFinishListening = onFinishListening,
                    onCancelListening = onCancelListening,
                    onReplayLatest = onReplayLatest,
                    onOpenApprovals = {
                        scope.launch { pagerState.animateScrollToPage(1) }
                    },
                    onOpenThread = {
                        scope.launch { pagerState.animateScrollToPage(2) }
                    },
                )
                1 -> ApprovalsPage(
                    uiState = uiState,
                    onRefresh = onRefreshApprovals,
                    onApprove = onApprove,
                    onDeny = onDeny,
                )
                else -> ConversationThreadPage(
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
            hasPendingApprovals = uiState.pendingApprovals.isNotEmpty(),
            modifier = Modifier
                .align(Alignment.TopCenter)
                .padding(top = 8.dp),
        )
    }
}

@Composable
private fun PageDots(
    currentPage: Int,
    hasPendingApprovals: Boolean,
    modifier: Modifier = Modifier,
) {
    Row(
        modifier = modifier,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        repeat(3) { idx ->
            val selected = idx == currentPage
            val color = when {
                idx == 1 && hasPendingApprovals -> Color(0xFFFBBF24)
                selected -> Color(0xFFE5E7EB)
                else -> Color(0xFF4B5563)
            }
            Box(
                modifier = Modifier
                    .size(if (selected) 5.dp else 4.dp)
                    .clip(CircleShape)
                    .background(color),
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
    onFinishListening: () -> Unit,
    onCancelListening: () -> Unit,
    onReplayLatest: () -> Unit,
    onOpenApprovals: () -> Unit,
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

    val isListening = uiState.state == CharmState.LISTENING
    val compactOrb = !isListening && uiState.caption.length > 24 &&
        (uiState.state == CharmState.SPEAKING || uiState.state == CharmState.IDLE || uiState.state == CharmState.THINKING)
    val orbSize by animateDpAsState(
        targetValue = when {
            isListening -> 74.dp
            compactOrb -> 50.dp
            else -> 84.dp
        },
        animationSpec = tween(durationMillis = 220, easing = FastOutSlowInEasing),
        label = "orbSize",
    )

    Column(
        modifier = Modifier
            .fillMaxSize()
            .combinedClickable(
                interactionSource = interactionSource,
                indication = null,
                onClick = { if (!isListening) onTapStage() },
                onDoubleClick = { if (isListening) onFinishListening() },
                onLongClick = { if (!isListening) onLongPressStage() },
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

        if (!isListening && uiState.pendingApprovals.isNotEmpty()) {
            Spacer(modifier = Modifier.height(4.dp))
            Box(
                modifier = Modifier
                    .clip(CircleShape)
                    .background(Color(0xFF3A280A))
                    .border(1.dp, Color(0xFFFBBF24), CircleShape)
                    .clickable(onClick = onOpenApprovals)
                    .padding(horizontal = 10.dp, vertical = 3.dp),
            ) {
                val n = uiState.pendingApprovals.size
                Text(
                    text = if (n == 1) "1 Approval ›" else "$n Approvals ›",
                    color = Color(0xFFFDE68A),
                    fontSize = 10.sp,
                    fontWeight = FontWeight.SemiBold,
                )
            }
        }

        Spacer(modifier = Modifier.height(8.dp))

        CharmAvatar(
            state = uiState.state,
            modifier = Modifier.size(orbSize),
        )

        Spacer(modifier = Modifier.height(8.dp))

        val useMarkdown = uiState.state != CharmState.LISTENING &&
            uiState.state != CharmState.ERROR &&
            uiState.state != CharmState.UNCONFIGURED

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
            if (useMarkdown) {
                Text(
                    text = renderCharmMarkdown(uiState.caption),
                    color = if (uiState.state == CharmState.IDLE) Color(0xFFF3F4F6) else Color(0xFFE5E7EB),
                    fontSize = 13.sp,
                    lineHeight = 17.sp,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.fillMaxWidth(),
                )
            } else {
                Text(
                    text = uiState.caption,
                    color = when (uiState.state) {
                        CharmState.ERROR -> Color(0xFFFCA5A5)
                        CharmState.LISTENING -> Color(0xFF67E8F9)
                        else -> Color(0xFF9CA3AF)
                    },
                    fontSize = 13.sp,
                    lineHeight = 17.sp,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        }

        Spacer(modifier = Modifier.height(6.dp))

        if (isListening) {
            Row(
                horizontalArrangement = Arrangement.spacedBy(12.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(
                    modifier = Modifier
                        .size(44.dp)
                        .clip(CircleShape)
                        .background(Color(0xFF3B1518))
                        .border(1.dp, Color(0xFFEF4444), CircleShape)
                        .clickable(onClick = onCancelListening),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "✕",
                        color = Color(0xFFFCA5A5),
                        fontSize = 16.sp,
                        fontWeight = FontWeight.Bold,
                    )
                }
                Box(
                    modifier = Modifier
                        .height(44.dp)
                        .clip(CircleShape)
                        .background(Color(0xFF103747))
                        .border(1.5.dp, Color(0xFF22D3EE), CircleShape)
                        .clickable(onClick = onFinishListening)
                        .padding(horizontal = 18.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "Send ✓",
                        color = Color(0xFFE0F2FE),
                        fontSize = 13.sp,
                        fontWeight = FontWeight.SemiBold,
                    )
                }
            }
        } else {
            Row(
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = if (!uiState.soundEnabled) "Muted" else "Approvals",
                    color = if (uiState.pendingApprovals.isNotEmpty()) Color(0xFFFBBF24) else Color(0xFF6B7280),
                    fontSize = 10.sp,
                    fontWeight = FontWeight.Medium,
                    modifier = Modifier
                        .clip(CircleShape)
                        .clickable(onClick = onOpenApprovals)
                        .padding(horizontal = 8.dp, vertical = 4.dp),
                )
                Text(
                    text = if (uiState.messages.isNotEmpty()) "Chat (${uiState.messages.size})" else "Chat",
                    color = Color(0xFF6B7280),
                    fontSize = 10.sp,
                    fontWeight = FontWeight.Medium,
                    modifier = Modifier
                        .clip(CircleShape)
                        .clickable(onClick = onOpenThread)
                        .padding(horizontal = 8.dp, vertical = 4.dp),
                )
            }
        }
    }
}

@Composable
private fun ApprovalsPage(
    uiState: CharmUiState,
    onRefresh: () -> Unit,
    onApprove: (String) -> Unit,
    onDeny: (String) -> Unit,
) {
    val listState = rememberLazyListState()
    val scope = rememberCoroutineScope()
    val focusRequester = remember { FocusRequester() }

    LaunchedEffect(Unit) {
        runCatching { focusRequester.requestFocus() }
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
        contentPadding = PaddingValues(start = 20.dp, end = 20.dp, top = 28.dp, bottom = 42.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        item(key = "header") {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                val count = uiState.pendingApprovals.size
                Text(
                    text = if (count > 0) "Approvals ($count)" else "Approvals",
                    color = if (count > 0) Color(0xFFFBBF24) else Color(0xFFE5E7EB),
                    fontSize = 12.sp,
                    fontWeight = FontWeight.SemiBold,
                )
                Text(
                    text = if (uiState.approvalsLoading) "..." else "Refresh",
                    color = Color(0xFF7DD3FC),
                    fontSize = 11.sp,
                    fontWeight = FontWeight.Medium,
                    modifier = Modifier
                        .clip(CircleShape)
                        .background(Color(0xFF142230))
                        .clickable(enabled = !uiState.approvalsLoading, onClick = onRefresh)
                        .padding(horizontal = 10.dp, vertical = 4.dp),
                )
            }
        }

        if (uiState.pendingApprovals.isEmpty()) {
            item(key = "empty") {
                Text(
                    text = if (uiState.approvalsLoading) "Checking pending approvals..." else "No pending approvals",
                    color = Color(0xFF9CA3AF),
                    fontSize = 12.sp,
                    textAlign = TextAlign.Center,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = 26.dp),
                )
            }
        } else {
            items(uiState.pendingApprovals, key = { it.id }) { apr ->
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(16.dp))
                        .background(Color(0xFF14161C))
                        .border(1.dp, Color(0xFF3F2E12), RoundedCornerShape(16.dp))
                        .padding(12.dp),
                ) {
                    val meta = buildList {
                        if (apr.channelId.isNotBlank()) add("#${apr.channelId}")
                        if (apr.riskLevel.isNotBlank()) add(apr.riskLevel)
                    }.joinToString(" · ")
                    if (meta.isNotEmpty()) {
                        Text(
                            text = meta,
                            color = Color(0xFF9CA3AF),
                            fontSize = 9.sp,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Spacer(modifier = Modifier.height(2.dp))
                    }
                    Text(
                        text = apr.toolName,
                        color = Color(0xFFFBBF24),
                        fontSize = 12.sp,
                        fontWeight = FontWeight.SemiBold,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (apr.summary.isNotBlank()) {
                        Spacer(modifier = Modifier.height(4.dp))
                        Text(
                            text = renderCharmMarkdown(apr.summary),
                            color = Color(0xFFF3F4F6),
                            fontSize = 11.sp,
                            lineHeight = 15.sp,
                        )
                    }
                    if (apr.argsPreview.isNotBlank()) {
                        Spacer(modifier = Modifier.height(4.dp))
                        Text(
                            text = apr.argsPreview,
                            color = Color(0xFF93C5FD),
                            fontFamily = FontFamily.Monospace,
                            fontSize = 10.sp,
                            lineHeight = 13.sp,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    Spacer(modifier = Modifier.height(8.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(16.dp, Alignment.CenterHorizontally),
                    ) {
                        Box(
                            modifier = Modifier
                                .size(44.dp)
                                .clip(CircleShape)
                                .background(Color(0xFF3F1D1D))
                                .border(1.5.dp, Color(0xFFEF4444), CircleShape)
                                .clickable { onDeny(apr.id) },
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "✕",
                                color = Color(0xFFFCA5A5),
                                fontSize = 17.sp,
                                fontWeight = FontWeight.Bold,
                            )
                        }
                        Box(
                            modifier = Modifier
                                .size(44.dp)
                                .clip(CircleShape)
                                .background(Color(0xFF143825))
                                .border(1.5.dp, Color(0xFF22C55E), CircleShape)
                                .clickable { onApprove(apr.id) },
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "✓",
                                color = Color(0xFF86EFAC),
                                fontSize = 18.sp,
                                fontWeight = FontWeight.Bold,
                            )
                        }
                    }
                }
            }
        }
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
                                text = renderCharmMarkdown(turn.text),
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
            CharmState.LISTENING, CharmState.SPEAKING -> {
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
            CharmState.IDLE -> {
                drawArc(
                    color = Color(0xFF9CA3AF),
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
