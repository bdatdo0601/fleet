package com.fleet.charm

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.sp

private val CODE_STYLE = SpanStyle(
    fontFamily = FontFamily.Monospace,
    fontSize = 11.sp,
    color = Color(0xFF93C5FD),
    background = Color(0xFF161B24),
)

private val HEADING_STYLE = SpanStyle(
    fontWeight = FontWeight.SemiBold,
    color = Color(0xFFFAFAFA),
)

private val QUOTE_STYLE = SpanStyle(
    fontStyle = FontStyle.Italic,
    color = Color(0xFF9CA3AF),
)

private val BOLD_STYLE = SpanStyle(fontWeight = FontWeight.Bold, color = Color(0xFFFAFAFA))
private val ITALIC_STYLE = SpanStyle(fontStyle = FontStyle.Italic)
private val STRIKE_STYLE = SpanStyle(textDecoration = TextDecoration.LineThrough, color = Color(0xFF9CA3AF))
private val LINK_STYLE = SpanStyle(color = Color(0xFF7DD3FC), textDecoration = TextDecoration.Underline)

private val HEADING_REGEX = Regex("""^\s{0,3}#{1,6}\s+(.*)$""")
private val BULLET_REGEX = Regex("""^(\s*)[-*+]\s+(.*)$""")
private val QUOTE_REGEX = Regex("""^\s*>\s?(.*)$""")

fun renderCharmMarkdown(raw: String): AnnotatedString {
    val normalized = raw.replace("\r\n", "\n").trim()
    if (normalized.isEmpty()) return AnnotatedString("")

    val lines = normalized.split('\n')
    return buildAnnotatedString {
        var inFence = false
        var firstOut = true

        for (line in lines) {
            val trimmed = line.trim()
            if (trimmed.startsWith("```")) {
                inFence = !inFence
                continue
            }

            if (!firstOut) {
                append('\n')
            }
            firstOut = false

            if (inFence) {
                pushStyle(CODE_STYLE)
                append(line)
                pop()
                continue
            }

            val headingMatch = HEADING_REGEX.matchEntire(line)
            if (headingMatch != null) {
                pushStyle(HEADING_STYLE)
                appendInlineMarkdown(headingMatch.groupValues[1])
                pop()
                continue
            }

            val quoteMatch = QUOTE_REGEX.matchEntire(line)
            if (quoteMatch != null) {
                pushStyle(QUOTE_STYLE)
                append("│ ")
                appendInlineMarkdown(quoteMatch.groupValues[1])
                pop()
                continue
            }

            val bulletMatch = BULLET_REGEX.matchEntire(line)
            if (bulletMatch != null) {
                val indent = if (bulletMatch.groupValues[1].length >= 2) "  " else ""
                append(indent)
                append("• ")
                appendInlineMarkdown(bulletMatch.groupValues[2])
                continue
            }

            appendInlineMarkdown(line)
        }
    }
}

private fun AnnotatedString.Builder.appendInlineMarkdown(line: String) {
    var i = 0
    val n = line.length
    while (i < n) {
        if (line[i] == '`') {
            val end = line.indexOf('`', i + 1)
            if (end > i + 1) {
                pushStyle(CODE_STYLE)
                append(line.substring(i + 1, end))
                pop()
                i = end + 1
                continue
            }
        }

        if (line[i] == '[') {
            val closeBracket = line.indexOf(']', i + 1)
            if (closeBracket > i + 1 && closeBracket + 1 < n && line[closeBracket + 1] == '(') {
                val closeParen = line.indexOf(')', closeBracket + 2)
                if (closeParen > closeBracket + 2) {
                    pushStyle(LINK_STYLE)
                    append(line.substring(i + 1, closeBracket))
                    pop()
                    i = closeParen + 1
                    continue
                }
            }
        }

        if (i + 1 < n && ((line[i] == '*' && line[i + 1] == '*') || (line[i] == '_' && line[i + 1] == '_'))) {
            val delim = line.substring(i, i + 2)
            val end = line.indexOf(delim, i + 2)
            if (end > i + 2) {
                pushStyle(BOLD_STYLE)
                appendInlineMarkdown(line.substring(i + 2, end))
                pop()
                i = end + 2
                continue
            }
        }

        if (i + 1 < n && line[i] == '~' && line[i + 1] == '~') {
            val end = line.indexOf("~~", i + 2)
            if (end > i + 2) {
                pushStyle(STRIKE_STYLE)
                appendInlineMarkdown(line.substring(i + 2, end))
                pop()
                i = end + 2
                continue
            }
        }

        if (line[i] == '*' && (i + 1 >= n || line[i + 1] != ' ')) {
            val end = line.indexOf('*', i + 1)
            if (end > i + 1 && line[end - 1] != ' ') {
                pushStyle(ITALIC_STYLE)
                appendInlineMarkdown(line.substring(i + 1, end))
                pop()
                i = end + 1
                continue
            }
        }

        if (line[i] == '_' && (i == 0 || !line[i - 1].isLetterOrDigit()) && i + 1 < n && line[i + 1] != ' ') {
            val end = line.indexOf('_', i + 1)
            if (end > i + 1 && (end + 1 >= n || !line[end + 1].isLetterOrDigit())) {
                pushStyle(ITALIC_STYLE)
                appendInlineMarkdown(line.substring(i + 1, end))
                pop()
                i = end + 1
                continue
            }
        }

        append(line[i])
        i++
    }
}
