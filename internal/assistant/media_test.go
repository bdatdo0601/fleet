package assistant

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func TestMediaEncodingAndValidators(t *testing.T) {
	smallPNG := makeTestPNGBytes(t, 64, 48)
	uri, mimeType, err := encodeImageBytesDataURI(smallPNG, "image/png")
	if err != nil {
		t.Fatalf("encodeImageBytesDataURI small failed: %v", err)
	}
	if mimeType != "image/png" || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("unexpected small png output: mime=%q uri=%q", mimeType, uri[:min(40, len(uri))])
	}

	largePNG := makeTestPNGBytes(t, 2000, 1000)
	uri2, mime2, err := encodeImageBytesDataURI(largePNG, "image/png")
	if err != nil {
		t.Fatalf("encodeImageBytesDataURI large failed: %v", err)
	}
	if mime2 != "image/jpeg" || !strings.HasPrefix(uri2, "data:image/jpeg;base64,") {
		t.Fatalf("expected downscaled image/jpeg, got mime=%q", mime2)
	}

	if _, _, err := encodeImageBytesDataURI([]byte("not an image"), "text/plain"); err == nil {
		t.Fatal("expected non-image MIME rejection")
	}

	pages, err := parsePageRanges("1, 3-4, 2", 4)
	if err != nil {
		t.Fatalf("parsePageRanges failed: %v", err)
	}
	if len(pages) != 4 || pages[0] != 1 || pages[1] != 2 || pages[2] != 3 || pages[3] != 4 {
		t.Fatalf("unexpected parsed pages: %v", pages)
	}
	for _, bad := range []string{"0", "5-2", "abc", "1,,2"} {
		if _, err := parsePageRanges(bad, 4); err == nil {
			t.Fatalf("expected parsePageRanges(%q) to fail", bad)
		}
	}

	ts, err := validateVideoTimestamps([]string{"1", "00:05", "01:02:03.5", "02:00", "03:00"}, 4)
	if err != nil || len(ts) != 4 {
		t.Fatalf("validateVideoTimestamps unexpected: ts=%v err=%v", ts, err)
	}
	if _, err := validateVideoTimestamps([]string{"00:00;rm -rf /"}, 4); err == nil {
		t.Fatal("expected invalid timestamp rejection")
	}
}

func TestFlattenPromptPartsAndUserImageVision(t *testing.T) {
	msgs := []ChatMessage{
		{
			Role: "system",
			Content: []PromptPart{
				{Type: "text", Text: "Sys1"},
				{Type: "text", Text: "Sys2"},
			},
		},
		{
			Role: "user",
			Content: []ContentPart{
				{Type: "text", Text: "Describe this"},
				{Type: "image_url", ImageURL: &ImageURLPart{URL: "data:image/png;base64,AAA"}},
			},
		},
		{
			Role: "user",
			Content: []ContentPart{
				{Type: "image_url", ImageURL: &ImageURLPart{URL: "data:image/png;base64,BBB"}},
			},
		},
	}
	flat := flattenPromptParts(msgs)
	if flat[0].Content != "Sys1\n\nSys2" {
		t.Fatalf("unexpected flattened system: %v", flat[0].Content)
	}
	if flat[1].Content != "Describe this" {
		t.Fatalf("unexpected flattened user text: %v", flat[1].Content)
	}
	if flat[2].Content != "[image omitted for local model]" {
		t.Fatalf("expected image omitted note, got %v", flat[2].Content)
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	pngBytes := makeTestPNGBytes(t, 16, 16)
	rec, err := eng.SaveUploadedFile("general", "chart.png", "image/png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := eng.store.AppendMessage(Message{
		ChannelID: "general",
		Role:      "user",
		Content:   "What is in this chart?",
		Widgets: []WidgetPayload{{
			Kind: "files",
			Data: map[string]any{"files": []any{fileWidgetEntry(rec)}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, _ := eng.store.GetChannel("general")
	built := eng.buildPromptMessagesWithTurnContext(t.Context(), *ch, []Message{msg}, nil, "", "", "chat", "")
	if len(built) != 2 {
		t.Fatalf("expected system + user messages, got %d", len(built))
	}
	parts, ok := built[1].Content.([]ContentPart)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected multimodal ContentPart slice on user message, got %T (%+v)", built[1].Content, built[1].Content)
	}
	if parts[0].Type != "text" || !strings.Contains(parts[0].Text, "/work/in/: chart.png") {
		t.Fatalf("expected staged sandbox hint in text part: %+v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil || !strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("expected image_url data URI in part 1: %+v", parts[1])
	}
}

func TestSandboxViewMediaAndBatchVisionFollowUp(t *testing.T) {
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	cfg.Sandbox.Profiles = []string{"media"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := makeTestPNGBytes(t, 24, 24)
	if err := os.WriteFile(filepath.Join(workDir, "in", "photo.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "in", "invoice.pdf"), []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "in", "clip.mp4"), []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, 0o644); err != nil {
		t.Fatal(err)
	}

	runner.execFn = func(opts SandboxExecOpts) (SandboxRawResult, error) {
		if len(opts.Command) >= 2 && strings.HasSuffix(opts.Command[1], ".py") {
			scriptBytes, _ := os.ReadFile(filepath.Join(workDir, strings.TrimPrefix(opts.Command[1], "/work/")))
			script := string(scriptBytes)
			if strings.Contains(script, "pdftoppm") {
				idx := strings.Index(script, ".fleet_view_")
				if idx >= 0 {
					prefix := script[idx : idx+20] // .fleet_view_<8hex>
					_ = os.WriteFile(filepath.Join(workDir, prefix+"_p1.png"), pngBytes, 0o644)
				}
			} else if strings.Contains(script, "ffmpeg") {
				idx := strings.Index(script, ".fleet_view_")
				if idx >= 0 {
					prefix := script[idx : idx+20]
					_ = os.WriteFile(filepath.Join(workDir, prefix+"_f0.png"), pngBytes, 0o644)
				}
			}
		}
		return SandboxRawResult{ExitCode: 0}, nil
	}

	var media []ContentPart
	tctx := &toolExecContext{
		ChannelID:    "general",
		Source:       "chat",
		Config:       eng.Config(),
		PendingMedia: &media,
	}

	// 1. Direct image inspection.
	resImg, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v1", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"in/photo.png"}`},
	}, tctx)
	if err != nil || !strings.Contains(resImg, `"images_attached":1`) || countVisionImageParts(media) != 1 {
		t.Fatalf("expected PNG attached to PendingMedia, res=%s err=%v media=%d", resImg, err, len(media))
	}

	// 2. PDF page rendering via pdftoppm and cleanup of .fleet_view_* temp PNGs.
	media = nil
	resPDF, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v2", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"in/invoice.pdf","pages":"1"}`},
	}, tctx)
	if err != nil || !strings.Contains(resPDF, `"pages_rendered":[1]`) || countVisionImageParts(media) != 1 {
		t.Fatalf("expected PDF page rendered and attached, res=%s err=%v media=%d", resPDF, err, len(media))
	}
	leftover, _ := filepath.Glob(filepath.Join(workDir, ".fleet_view_*"))
	if len(leftover) != 0 {
		t.Fatalf("expected .fleet_view_* temp files cleaned up, got %v", leftover)
	}

	// 3. Video frame extraction via ffmpeg.
	media = nil
	resVid, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v3", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"in/clip.mp4","timestamps":["00:00:01"]}`},
	}, tctx)
	if err != nil || !strings.Contains(resVid, `"images_attached":1`) || countVisionImageParts(media) != 1 {
		t.Fatalf("expected video frame attached, res=%s err=%v media=%d", resVid, err, len(media))
	}

	// 4. Path traversal rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v4", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"../outside.png"}`},
	}, tctx); err == nil {
		t.Fatal("expected path traversal rejection")
	}

	// 5. End-to-end executeToolBatch appends synthetic role="user" multimodal message after tool message.
	var mu sync.Mutex
	var capturedMsgs []ChatMessage
	round := 0
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		round++
		curRound := round
		if curRound == 2 {
			capturedMsgs = body.Messages
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if curRound == 1 {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_view\",\"type\":\"function\",\"function\":{\"name\":\"sandbox_view_media\",\"arguments\":\"{\\\"path\\\":\\\"in/photo.png\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"I see a blue square.\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
	}))
	defer mockLLM.Close()

	cfg = eng.Config()
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	ch, _ := eng.store.GetChannel("general")
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *ch, "chat", "inspect in/photo.png", "", turnOptions{}); err != nil {
		t.Fatalf("runAgentTurn failed: %v", err)
	}
	if len(capturedMsgs) < 2 {
		t.Fatalf("expected captured round 2 messages, got %d", len(capturedMsgs))
	}
	lastMsg := capturedMsgs[len(capturedMsgs)-1]
	if lastMsg.Role != "user" {
		t.Fatalf("expected synthetic user visual message at end of batch, got role=%q", lastMsg.Role)
	}
	rawParts, _ := json.Marshal(lastMsg.Content)
	if !strings.Contains(string(rawParts), "data:image/png;base64,") {
		t.Fatalf("expected image_url data URI in synthetic visual message, got %s", string(rawParts))
	}
}
