package server

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func startAssistantRPCTelemetrySink(
	ctx context.Context,
	stateRoot string,
	rpcClient *assistant.FleetRPCClient,
) (func(telemetry.InferenceCall), func()) {
	if rpcClient == nil {
		return nil, func() {}
	}
	ch := make(chan telemetry.InferenceCall, 512)
	var wg sync.WaitGroup
	wg.Go(func() {
		forward := func(rec telemetry.InferenceCall) {
			rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := rpcClient.RecordInferenceCall(rCtx, rec)
			cancel()
			if err != nil && stateRoot != "" {
				observability.DefaultHose(stateRoot).RecordInferenceCall(rec)
			}
		}
		replayAssistantSpoolOverRPC(ctx, stateRoot, rpcClient)
		for rec := range ch {
			forward(rec)
		}
	})

	var closeOnce sync.Once
	sink := func(rec telemetry.InferenceCall) {
		select {
		case ch <- rec:
		default:
			if stateRoot != "" {
				observability.DefaultHose(stateRoot).RecordInferenceCall(rec)
			}
		}
	}
	stop := func() {
		closeOnce.Do(func() {
			close(ch)
			wg.Wait()
		})
	}
	return sink, stop
}

func replayAssistantSpoolOverRPC(ctx context.Context, stateRoot string, rpcClient *assistant.FleetRPCClient) {
	if strings.TrimSpace(stateRoot) == "" || rpcClient == nil {
		return
	}
	spoolDir := filepath.Join(filepath.Clean(stateRoot), "telemetry")
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "hose-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		path := filepath.Join(spoolDir, name)
		if replayOneAssistantSpoolFile(ctx, path, rpcClient) {
			_ = os.Remove(path)
		}
	}
}

func replayOneAssistantSpoolFile(ctx context.Context, path string, rpcClient *assistant.FleetRPCClient) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if ctx.Err() != nil {
			return false
		}
		var outer struct {
			Kind    string `json:"kind"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &outer) != nil || outer.Kind != "log" || outer.Payload == "" {
			continue
		}
		rec, ok := decodeSpooledInferenceCall(outer.Payload)
		if !ok {
			continue
		}
		rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		rErr := rpcClient.RecordInferenceCall(rCtx, rec)
		cancel()
		if rErr != nil {
			return false
		}
	}
	return sc.Err() == nil
}

func decodeSpooledInferenceCall(payload string) (telemetry.InferenceCall, bool) {
	var raw map[string]any
	if json.Unmarshal([]byte(payload), &raw) != nil || raw == nil {
		return telemetry.InferenceCall{}, false
	}
	if rowStr(raw, "source") != "inference_call" {
		return telemetry.InferenceCall{}, false
	}
	return telemetry.InferenceCall{
		Source:           rowStr(raw, "service"),
		CreatedAt:        rowStr(raw, "_time"),
		Lane:             rowStr(raw, "lane"),
		Module:           rowStr(raw, "module"),
		Stream:           rowStr(raw, "stream"),
		CallKind:         rowStr(raw, "call_kind"),
		Provider:         rowStr(raw, "provider"),
		UpstreamProvider: rowStr(raw, "upstream_provider"),
		Model:            rowStr(raw, "model"),
		ChannelID:        rowStr(raw, "channel_id"),
		TopicID:          rowStr(raw, "topic_id"),
		RoundNum:         int(rowInt(raw, "round_num")),
		IsLocal:          rowBool(raw, "is_local"),
		IsFallback:       rowBool(raw, "is_fallback"),
		Status:           rowStr(raw, "status"),
		HTTPStatus:       int(rowInt(raw, "http_status")),
		FinishReason:     rowStr(raw, "finish_reason"),
		ErrorText:        rowStr(raw, "error_text"),
		DurationMS:       rowInt(raw, "duration_ms"),
		TTFTMS:           rowInt(raw, "ttft_ms"),
		PromptTokens:     int(rowInt(raw, "prompt_tokens")),
		CachedTokens:     int(rowInt(raw, "cached_tokens")),
		CompletionTokens: int(rowInt(raw, "completion_tokens")),
		ReasoningTokens:  int(rowInt(raw, "reasoning_tokens")),
		CostUSD:          rowFloat(raw, "cost_usd"),
	}, true
}
