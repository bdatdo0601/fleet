package com.fleet.charm

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class CharmControllerLogicTest {
    @Test
    fun stateFlowUpdatePreservesConcurrentMutations() = runTest {
        val state = MutableStateFlow(CharmUiState())
        val jobs = (1..100).map { i ->
            launch(Dispatchers.Default) {
                state.update { cur ->
                    cur.copy(approvalNoticeSeq = cur.approvalNoticeSeq + 1, speechHintsCount = maxOf(cur.speechHintsCount, i))
                }
            }
        }
        jobs.joinAll()
        assertEquals(100, state.value.approvalNoticeSeq)
        assertEquals(100, state.value.speechHintsCount)
    }

    @Test
    fun mergeAppendedTurnReplacesLocalPlaceholderAndCapsHistory() {
        val local = ChatTurn(
            id = "local-1",
            role = "user",
            text = "Voice note",
            serverId = Long.MAX_VALUE,
            orderKey = 1L,
        )
        val serverUser = ChatTurn(
            id = "42",
            role = "user",
            text = "Check cluster status",
            serverId = 42L,
            orderKey = 2L,
        )

        val afterLocal = CharmController.mergeAppendedTurn(emptyList(), local)
        assertEquals(1, afterLocal.size)
        val afterServer = CharmController.mergeAppendedTurn(afterLocal, serverUser)
        assertEquals(1, afterServer.size)
        assertEquals("42", afterServer[0].id)
        assertEquals("Check cluster status", afterServer[0].text)

        var list = emptyList<ChatTurn>()
        for (i in 1..50) {
            list = CharmController.mergeAppendedTurn(
                list,
                ChatTurn(id = "$i", role = "assistant", text = "reply $i", serverId = i.toLong(), orderKey = i.toLong()),
            )
        }
        assertEquals(CharmController.MAX_HISTORY_TURNS, list.size)
        assertEquals("11", list.first().id)
        assertEquals("50", list.last().id)
    }

    @Test
    fun mergeHistoryTurnsPreservesSpokenTextAndDeduplicatesLocalTurns() {
        val existing = listOf(
            ChatTurn(id = "local-9", role = "user", text = "hello", serverId = Long.MAX_VALUE, orderKey = 1L),
            ChatTurn(id = "10", role = "assistant", text = "hi", spokenText = "hi there", serverId = 10L, orderKey = 2L),
        )
        val fetched = listOf(
            ChatTurn(id = "9", role = "user", text = "hello", serverId = 9L, orderKey = 0L),
            ChatTurn(id = "10", role = "assistant", text = "hi", spokenText = "", serverId = 10L, orderKey = 1L),
        )

        val merged = CharmController.mergeHistoryTurns(existing, fetched)
        assertEquals(2, merged.size)
        assertEquals("9", merged[0].id)
        assertEquals("10", merged[1].id)
        assertEquals("hi there", merged[1].spokenText)
    }

    @Test
    fun stripSpeakTagsAndSplitSpokenSentences() {
        assertEquals("Hello world. Details follow.", CharmController.stripSpeakTags("<SPEAK>Hello world.</speak>Details follow."))

        val chunks = CharmController.splitSpokenSentences(
            "First short sentence. Second short sentence! Third sentence that forces a split here?",
            maxChunkChars = 48,
        )
        assertEquals(2, chunks.size)
        assertEquals("First short sentence. Second short sentence!", chunks[0])
        assertEquals("Third sentence that forces a split here?", chunks[1])
    }

    @Test
    fun parseApprovalValidatesAndFormatsFields() {
        assertNull(CharmController.parseApproval(JSONObject().put("id", "  ")))

        val parsed = CharmController.parseApproval(
            JSONObject()
                .put("id", "apr-1")
                .put("status", "PENDING")
                .put("server_name", "gcal")
                .put("tool_name", "")
                .put("summary", "Create event")
                .put("risk_level", "medium")
                .put("channel_id", "general")
                .put("topic_id", "top-1")
                .put("args_json", "{\n  \"title\": \"Sync\"\n}"),
        )
        assertNotNull(parsed)
        assertEquals("pending", parsed!!.status)
        assertEquals("apr-1", parsed.approval.id)
        assertEquals("gcal", parsed.approval.toolName)
        assertEquals("""{   "title": "Sync" }""", parsed.approval.argsPreview)
    }

    @Test
    fun keepScreenOnOnlyDuringActiveTurnStates() {
        assertTrue(shouldKeepScreenOn(CharmState.CONNECTING))
        assertTrue(shouldKeepScreenOn(CharmState.LISTENING))
        assertTrue(shouldKeepScreenOn(CharmState.THINKING))
        assertTrue(shouldKeepScreenOn(CharmState.SPEAKING))

        assertFalse(shouldKeepScreenOn(CharmState.UNCONFIGURED))
        assertFalse(shouldKeepScreenOn(CharmState.IDLE))
        assertFalse(shouldKeepScreenOn(CharmState.ERROR))
    }

    @Test
    fun parseSseActionHandlesDottedAssistantProtocol() {
        val started = CharmController.parseSseAction(
            "run.started",
            JSONObject()
                .put("topic_id", "top-1")
                .put("data", JSONObject().put("phase", "thinking")),
        )
        assertEquals(CharmController.SseAction.RunStarted("top-1"), started)

        val toolStart = CharmController.parseSseAction(
            "run.tool",
            JSONObject().put("data", JSONObject().put("state", "start").put("tool", "web_search")),
        )
        assertEquals(CharmController.SseAction.ToolStart("web_search"), toolStart)
        assertNull(
            CharmController.parseSseAction(
                "run.tool",
                JSONObject().put("data", JSONObject().put("state", "done").put("tool", "web_search")),
            ),
        )

        assertNull(
            CharmController.parseSseAction(
                "run.delta",
                JSONObject().put("data", JSONObject().put("kind", "reasoning").put("delta", "internal")),
            ),
        )
        val textDelta = CharmController.parseSseAction(
            "run.delta",
            JSONObject().put("data", JSONObject().put("kind", "text").put("delta", "Hello")),
        )
        assertEquals(CharmController.SseAction.TextDelta("Hello"), textDelta)

        val msgCreated = CharmController.parseSseAction(
            "message.created",
            JSONObject()
                .put("topic_id", "top-1")
                .put(
                    "data",
                    JSONObject()
                        .put("id", 77L)
                        .put("role", "assistant")
                        .put("content", "<speak>All good</speak>")
                        .put("spoken_text", "All good"),
                ),
        )
        assertEquals(
            CharmController.SseAction.MessageDone(77L, "assistant", "<speak>All good</speak>", "All good", "top-1"),
            msgCreated,
        )

        val runEndedErr = CharmController.parseSseAction(
            "run.ended",
            JSONObject().put("data", JSONObject().put("status", "error").put("error", "model timeout")),
        )
        assertEquals(CharmController.SseAction.RunEnded("error", "model timeout", null), runEndedErr)

        val runEndedMsg = CharmController.parseSseAction(
            "run.ended",
            JSONObject()
                .put("topic_id", "top-2")
                .put(
                    "data",
                    JSONObject()
                        .put("status", "completed")
                        .put(
                            "message",
                            JSONObject()
                                .put("id", 88L)
                                .put("role", "assistant")
                                .put("content", "Done"),
                        ),
                ),
        )
        assertEquals(
            CharmController.SseAction.RunEnded(
                "completed",
                "",
                CharmController.SseAction.MessageDone(88L, "assistant", "Done", "", "top-2"),
            ),
            runEndedMsg,
        )
    }
}
