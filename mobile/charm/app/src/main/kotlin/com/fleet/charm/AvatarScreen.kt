package com.fleet.charm

import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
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
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.delay
import kotlin.math.sin

@OptIn(ExperimentalFoundationApi::class)
@Composable
fun AvatarScreen(
    uiState: CharmUiState,
    onTap: () -> Unit,
    onLongPress: () -> Unit,
    onApprove: () -> Unit = {},
    onDeny: () -> Unit = {},
) {
    val interactionSource = remember { MutableInteractionSource() }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black)
            .combinedClickable(
                interactionSource = interactionSource,
                indication = null,
                onClick = onTap,
                onLongClick = onLongPress,
            )
            .padding(horizontal = 22.dp, vertical = 18.dp),
        contentAlignment = Alignment.Center,
    ) {
        if (uiState.state == CharmState.NEEDS_APPROVAL && uiState.pendingApproval != null) {
            ApprovalPrompt(
                subStatus = uiState.subStatus,
                caption = uiState.caption,
                onApprove = onApprove,
                onDeny = onDeny,
            )
        } else {
            Column(
                modifier = Modifier.fillMaxSize(),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.Center,
            ) {
                Text(
                    text = uiState.subStatus,
                    color = Color(0xFF6B7280),
                    fontSize = 10.sp,
                    fontWeight = FontWeight.Medium,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Spacer(modifier = Modifier.height(8.dp))
                CharmAvatar(
                    state = uiState.state,
                    modifier = Modifier.size(92.dp),
                )
                Spacer(modifier = Modifier.height(10.dp))
                Text(
                    text = uiState.caption,
                    color = when (uiState.state) {
                        CharmState.ERROR -> Color(0xFFFCA5A5)
                        CharmState.IDLE -> Color(0xFF9CA3AF)
                        else -> Color(0xFFE5E7EB)
                    },
                    fontSize = 13.sp,
                    lineHeight = 16.sp,
                    textAlign = TextAlign.Center,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.fillMaxWidth(0.9f),
                )
            }
        }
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
        modifier = Modifier.fillMaxSize(),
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
            maxLines = 2,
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
