package assistant

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/mcpfmt"
)

const (
	defaultToolResultMaxBytes    = 12 * 1024
	toolOutputDefaultReadBytes   = 16 * 1024
	toolOutputMaxReadBytes       = 32 * 1024
	toolOutputMaxSpillBytes      = 4 * 1024 * 1024
	toolOutputMaxFilesPerChannel = 50
)

var toolOutputIDRE = regexp.MustCompile(`^out-[0-9a-f]{12}$`)

type mcpEmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Blob     string `json:"blob"`
}

func mcpMediaExtension(mimeType string) string {
	base := normalizeMIMEType(mimeType)
	switch base {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "application/pdf":
		return ".pdf"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav":
		return ".wav"
	case "audio/mp4":
		return ".m4a"
	case "audio/ogg":
		return ".ogg"
	}
	if exts, err := mime.ExtensionsByType(base); err == nil && len(exts) > 0 {
		return exts[0]
	}
	return ".bin"
}

func mcpStagedFilename(kind, uri, mimeType string) string {
	baseName := ""
	if strings.TrimSpace(uri) != "" {
		if u, err := url.Parse(strings.TrimSpace(uri)); err == nil && u.Path != "" {
			baseName = filepath.Base(u.Path)
		} else {
			baseName = filepath.Base(strings.TrimSpace(uri))
		}
	}
	if baseName == "" || baseName == "." || baseName == "/" || baseName == ".." {
		baseName = fmt.Sprintf("mcp_%s_%s%s", cmp.Or(kind, "blob"), randomScriptTag(), mcpMediaExtension(mimeType))
	}
	safe := SanitizeFileName(baseName)
	if filepath.Ext(safe) == "" {
		safe += mcpMediaExtension(mimeType)
	}
	return safe
}

type mcpContentItem struct {
	Type     string               `json:"type"`
	Text     string               `json:"text"`
	Data     string               `json:"data"`
	MimeType string               `json:"mimeType"`
	URI      string               `json:"uri"`
	Resource *mcpEmbeddedResource `json:"resource"`
}

func formatMCPContentItem(item mcpContentItem, onBinary func(kind, uri, mimeType, b64 string) string) string {
	if item.Type == "text" || (item.Type == "" && item.Text != "") {
		return item.Text
	}
	if item.Type == "resource" && item.Resource != nil {
		if item.Resource.Text != "" {
			return item.Resource.Text
		}
		uri := cmp.Or(item.Resource.URI, item.URI)
		mimeType := cmp.Or(item.Resource.MimeType, item.MimeType)
		if item.Resource.Blob != "" && onBinary != nil {
			if note := onBinary("resource", uri, mimeType, item.Resource.Blob); note != "" {
				return note
			}
		}
		return fmt.Sprintf("[resource content: %s]", cmp.Or(mimeType, uri, "omitted"))
	}
	if item.Data != "" && onBinary != nil {
		if note := onBinary(cmp.Or(item.Type, "binary"), item.URI, item.MimeType, item.Data); note != "" {
			return note
		}
	}
	return fmt.Sprintf("[%s content: %s]", cmp.Or(item.Type, "binary"), cmp.Or(item.MimeType, item.URI, "omitted"))
}

func unwrapMCPToolResultWithMedia(raw string, preferStructured bool, onBinary func(kind, uri, mimeType, b64 string) string) string {
	var env struct {
		Content           []mcpContentItem `json:"content"`
		StructuredContent json.RawMessage  `json:"structuredContent"`
		IsError           bool             `json:"isError"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return raw
	}
	structured := bytes.TrimSpace(env.StructuredContent)
	if len(env.Content) == 0 && len(structured) == 0 {
		return raw
	}

	parts := make([]string, 0, len(env.Content)+1)
	for _, item := range env.Content {
		if part := formatMCPContentItem(item, onBinary); part != "" {
			parts = append(parts, part)
		}
	}
	hasStructured := len(structured) > 0 && !bytes.Equal(structured, []byte("null"))
	if preferStructured && hasStructured {
		out := string(structured)
		if env.IsError {
			return "[MCP tool error]\n" + out
		}
		return out
	}
	if len(parts) == 0 && hasStructured {
		parts = append(parts, string(structured))
	}
	if len(parts) == 0 {
		return raw
	}
	out := strings.Join(parts, "\n\n")
	if env.IsError {
		return "[MCP tool error]\n" + out
	}
	return out
}

func (e *Engine) toolOutputsDir(channelID string) string {
	return filepath.Join(e.filesDir, SanitizeFileName(cmp.Or(strings.TrimSpace(channelID), "general")), "tool-outputs")
}

func (e *Engine) spillToolOutput(channelID, topicID, toolName, content string) (string, string, error) {
	if strings.TrimSpace(e.filesDir) == "" {
		return "", "", fmt.Errorf("tool output directory unavailable")
	}
	dir := e.toolOutputsDir(channelID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	outputID := randomHexID("out")
	spillPath := filepath.Join(dir, outputID+".txt")
	toWrite := content
	if len(toWrite) > toolOutputMaxSpillBytes {
		toWrite = truncateUTF8Bytes(toWrite, toolOutputMaxSpillBytes)
	}
	if err := os.WriteFile(spillPath, []byte(toWrite), 0o600); err != nil {
		return "", "", err
	}
	pruneToolOutputs(dir, toolOutputMaxFilesPerChannel)

	var stagedSandboxPath string
	if e.Config().Sandbox.Enabled && e.sandbox != nil {
		ch := cmp.Or(strings.TrimSpace(channelID), "general")
		if err := e.stageFileToSandboxIn(ch, spillPath, outputID+".txt"); err == nil {
			stagedSandboxPath = "/work/in/" + outputID + ".txt"
			_ = e.store.UpsertSandboxFileMeta(ch, "in/"+outputID+".txt", topicID, "tool_output", "", strings.TrimSpace(toolName))
		}
	}
	return outputID, stagedSandboxPath, nil
}

func pruneToolOutputs(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	type fileEntry struct {
		name    string
		modUnix int64
	}
	files := make([]fileEntry, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, infoErr := ent.Info()
		if infoErr != nil {
			continue
		}
		files = append(files, fileEntry{name: ent.Name(), modUnix: info.ModTime().UnixNano()})
	}
	if len(files) <= keep {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modUnix != files[j].modUnix {
			return files[i].modUnix < files[j].modUnix
		}
		return files[i].name < files[j].name
	})
	for i := range len(files) - keep {
		_ = os.Remove(filepath.Join(dir, files[i].name))
	}
}

func (e *Engine) stageMCPBinaryContent(channelID, topicID, toolName, kind, uri, mimeType, b64 string, pendingMedia *[]ContentPart) string {
	data, err := decodeBase64Payload(b64)
	if err != nil {
		return ""
	}
	maxBytes := e.maxSandboxFileBytes()
	if int64(len(data)) > maxBytes {
		return fmt.Sprintf("[MCP %s (%s) exceeds %d MB sandbox limit]", kind, formatByteSize(int64(len(data))), maxBytes/(1024*1024))
	}
	effMIME := detectFileMIME(uri, mimeType, data[:min(512, len(data))])
	if pendingMedia != nil && isSafeInlineImageMIME(effMIME) {
		if dataURI, outMIME, encErr := encodeImageBytesDataURI(data, effMIME); encErr == nil {
			appendVisionMediaParts(pendingMedia, []ContentPart{
				{Type: "text", Text: fmt.Sprintf("[MCP %s image (%s, %s)]", kind, formatByteSize(int64(len(data))), outMIME)},
				{Type: "image_url", ImageURL: &ImageURLPart{URL: dataURI, Detail: "auto"}},
			})
		}
	}
	if e != nil && e.Config().Sandbox.Enabled && e.sandbox != nil {
		ch := cmp.Or(strings.TrimSpace(channelID), "general")
		safeName := mcpStagedFilename(kind, uri, effMIME)
		absDst, cleanRel, pathErr := e.sandbox.ResolveWorkPath(ch, "in/"+safeName)
		if pathErr == nil {
			if mkErr := os.MkdirAll(filepath.Dir(absDst), 0o755); mkErr == nil {
				if wErr := os.WriteFile(absDst, data, 0o644); wErr == nil {
					_ = e.store.UpsertSandboxFileMeta(ch, cleanRel, topicID, "mcp", "", cmp.Or(strings.TrimSpace(uri), strings.TrimSpace(toolName)))
					return fmt.Sprintf("[MCP %s staged at /work/%s (cwd-relative: %s, %s, %s)]", kind, cleanRel, cleanRel, formatByteSize(int64(len(data))), effMIME)
				}
			}
		}
	}
	return fmt.Sprintf("[%s content: %s (%s)]", kind, effMIME, formatByteSize(int64(len(data))))
}

func (e *Engine) formatToolResultForLLM(channelID, topicID, toolName, raw string) string {
	return e.formatToolResultForLLMWithMedia(channelID, topicID, toolName, raw, nil)
}

func (e *Engine) unwrapToolOutputForCode(channelID, topicID, toolName, raw string, pendingMedia *[]ContentPart) string {
	if !strings.HasPrefix(toolName, "mcp__") {
		return raw
	}
	return unwrapMCPToolResultWithMedia(raw, true, func(kind, uri, mimeType, b64 string) string {
		return e.stageMCPBinaryContent(channelID, topicID, toolName, kind, uri, mimeType, b64, pendingMedia)
	})
}

func (e *Engine) unwrapToolOutputForLLM(channelID, topicID, toolName, raw string, pendingMedia *[]ContentPart) string {
	if !strings.HasPrefix(toolName, "mcp__") {
		return raw
	}
	return unwrapMCPToolResultWithMedia(raw, false, func(kind, uri, mimeType, b64 string) string {
		return e.stageMCPBinaryContent(channelID, topicID, toolName, kind, uri, mimeType, b64, pendingMedia)
	})
}

func (e *Engine) formatToolResultForLLMWithMedia(channelID, topicID, toolName, raw string, pendingMedia *[]ContentPart) string {
	if toolName == "tool_output_read" {
		return raw
	}
	shaped := e.unwrapToolOutputForLLM(channelID, topicID, toolName, raw, pendingMedia)
	if len(shaped) <= defaultToolResultMaxBytes {
		return shaped
	}
	prefix := ""
	headBudget := defaultToolResultMaxBytes
	if summary, ok := mcpfmt.PreviewLargeJSON(shaped, 240); ok && summary != "" {
		prefix = summary + "\n"
		headBudget = max(defaultToolResultMaxBytes-len(prefix), 1024)
	}
	head := truncateUTF8Bytes(shaped, headBudget)
	outID, stagedPath, err := e.spillToolOutput(channelID, topicID, toolName, shaped)
	if err != nil {
		return prefix + head + fmt.Sprintf("\n\n... [truncated: showing %d of %d bytes]", len(head), len(shaped))
	}
	sandboxHint := ""
	if stagedPath != "" {
		relPath := strings.TrimPrefix(stagedPath, "/work/")
		sandboxHint = fmt.Sprintf(" (also staged at %s in sandbox; use relative path %q in code_exec)", stagedPath, relPath)
	}
	footer := fmt.Sprintf(
		"\n\n... [truncated: showing %d of %d bytes; full output saved as output_id=%q — call `tool_output_read` with output_id=%q and offset=%d to read more%s]",
		len(head), len(shaped), outID, outID, len(head), sandboxHint,
	)
	return prefix + head + footer
}

func (e *Engine) execToolOutputRead(channelID string, args map[string]any) (any, error) {
	outputID := strArg(args, "output_id")
	if !toolOutputIDRE.MatchString(outputID) {
		return nil, newErr("invalid output_id", http.StatusBadRequest)
	}
	offset := max(intArg(args, "offset", 0), 0)
	maxBytes := intArg(args, "max_bytes", toolOutputDefaultReadBytes)
	if maxBytes <= 0 {
		maxBytes = toolOutputDefaultReadBytes
	}
	maxBytes = min(max(maxBytes, 256), toolOutputMaxReadBytes)

	data, err := os.ReadFile(filepath.Join(e.toolOutputsDir(channelID), outputID+".txt"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newErr(fmt.Sprintf("tool output %q not found", outputID), http.StatusNotFound)
		}
		return nil, err
	}
	if offset >= len(data) {
		return map[string]any{
			"output_id":   outputID,
			"offset":      offset,
			"next_offset": len(data),
			"total_bytes": len(data),
			"has_more":    false,
			"content":     "",
		}, nil
	}
	start := offset
	for start < len(data) && !utf8.RuneStart(data[start]) {
		start++
	}
	chunk := truncateUTF8Bytes(string(data[start:]), maxBytes)
	nextOffset := start + len(chunk)
	return map[string]any{
		"output_id":   outputID,
		"offset":      start,
		"next_offset": nextOffset,
		"total_bytes": len(data),
		"has_more":    nextOffset < len(data),
		"content":     chunk,
	}, nil
}
