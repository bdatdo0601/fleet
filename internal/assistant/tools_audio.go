package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
)

func (e *Engine) execSpeechVocabularyAddTool(args map[string]any) (any, error) {
	terms := strSliceArg(args, "terms")
	if len(terms) == 0 {
		return nil, newErr("terms is required", http.StatusBadRequest)
	}
	vocab, err := e.AddSpeechVocabulary(terms)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "added": terms, "vocabulary": vocab}, nil
}

func transcribeToolSpec() ToolSpec {
	return makeToolSpec("transcribe_audio", "Transcribe a local audio or voice-note file from sandbox /work or the assistant vault using local whisper-cli.", schemaObj(map[string]any{
		"source":   strProp("File location: sandbox (default) or vault"),
		"path":     strProp("Relative path inside sandbox /work (e.g. in/memo.m4a) or inside the assistant vault"),
		"vault":    strProp("Optional vault name when source=vault (default \"agent\")"),
		"language": strProp("Optional language code (e.g. en, vi) or auto"),
	}, "path"))
}

func (e *Engine) execTranscribeAudioTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	tcfg := normalizeTranscribeConfig(tctx.Config.Transcribe)
	if !tcfg.Enabled {
		return nil, newErr("audio transcription is disabled; enable transcribe in Assistant Settings", http.StatusBadRequest)
	}
	source := strings.ToLower(cmp.Or(strArg(args, "source"), "sandbox"))
	rawPath := strArg(args, "path")
	if rawPath == "" {
		return nil, newErr("path is required", http.StatusBadRequest)
	}
	if lang := strArg(args, "language"); lang != "" {
		tcfg.Language = lang
	}
	var absPath string
	switch source {
	case "sandbox":
		if e.sandbox == nil {
			return nil, newErr("sandbox unavailable", http.StatusServiceUnavailable)
		}
		abs, _, err := e.sandbox.ResolveWorkPath(tctx.ChannelID, rawPath)
		if err != nil {
			return nil, err
		}
		absPath = abs
	case "vault":
		v, _, err := e.ResolveVault(strArg(args, "vault"))
		if err != nil {
			return nil, err
		}
		_, full, err := v.ResolveRel(rawPath)
		if err != nil {
			return nil, err
		}
		absPath = full
	default:
		return nil, newErr("source must be \"sandbox\" or \"vault\"", http.StatusBadRequest)
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newErr(fmt.Sprintf("audio file %q not found", rawPath), http.StatusNotFound)
		}
		return nil, err
	}
	if fi.IsDir() {
		return nil, newErr(fmt.Sprintf("%q is a directory", rawPath), http.StatusBadRequest)
	}
	release, acqErr := e.acquireLocalCompute(ctx)
	if acqErr != nil {
		return nil, acqErr
	}
	defer release()
	text, err := e.transcribeWithTelemetry(ctx, e.getTranscriber(), tcfg, absPath, "transcribe.tool")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"source":     source,
		"path":       rawPath,
		"transcript": text,
	}, nil
}
