package assistant

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"strings"
)

func (e *Engine) discordUploadLimit() int64 {
	if e.discordMaxUploadBytes > 0 {
		return e.discordMaxUploadBytes
	}
	return defaultDiscordMaxUploadBytes
}

func extractWidgetFileRefs(widgets []WidgetPayload) []discordFileRef {
	seen := make(map[string]struct{})
	var refs []discordFileRef
	for _, w := range widgets {
		if w.Kind != "files" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		rawFiles, ok := dataMap["files"].([]any)
		if !ok {
			continue
		}
		for _, item := range rawFiles {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := fm["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			name, _ := fm["name"].(string)
			var size int64
			switch v := fm["size_bytes"].(type) {
			case float64:
				size = int64(v)
			case int64:
				size = v
			case int:
				size = int64(v)
			}
			refs = append(refs, discordFileRef{ID: id, Name: name, Size: size})
		}
	}
	return refs
}

func (e *Engine) readDiscordUploadFile(ref discordFileRef, remainingBudget int64) (discordUploadFile, string, bool) {
	f, fh, err := e.OpenStoredFile(ref.ID)
	if err != nil {
		return discordUploadFile{}, cmp.Or(ref.Name, ref.ID), false
	}
	defer func() { _ = fh.Close() }()
	size := f.SizeBytes
	if size <= 0 {
		if st, sErr := fh.Stat(); sErr == nil {
			size = st.Size()
		}
	}
	label := fmt.Sprintf("%s (%s)", f.Name, formatByteSize(size))
	if remainingBudget <= 0 || size > remainingBudget {
		return discordUploadFile{}, label, false
	}
	data, err := io.ReadAll(io.LimitReader(fh, remainingBudget+1))
	if err != nil || int64(len(data)) > remainingBudget {
		return discordUploadFile{}, label, false
	}
	return discordUploadFile{
		ID:       f.ID,
		Name:     f.Name,
		MimeType: f.MimeType,
		Size:     int64(len(data)),
		Data:     data,
	}, "", true
}

func (e *Engine) collectDiscordFiles(widgets []WidgetPayload) ([]discordUploadFile, []string) {
	refs := extractWidgetFileRefs(widgets)
	if len(refs) == 0 {
		return nil, nil
	}
	limit := e.discordUploadLimit()
	budget := limit
	if limit > discordUploadSafetyMargin {
		budget = limit - discordUploadSafetyMargin
	}
	var totalBytes int64
	var uploads []discordUploadFile
	var skipped []string
	for _, ref := range refs {
		if len(uploads) >= discordMaxFilesPerMessage {
			label := cmp.Or(ref.Name, ref.ID)
			if ref.Size > 0 {
				label = fmt.Sprintf("%s (%s)", label, formatByteSize(ref.Size))
			}
			skipped = append(skipped, label)
			continue
		}
		uf, skipLabel, ok := e.readDiscordUploadFile(ref, budget-totalBytes)
		if !ok {
			skipped = append(skipped, skipLabel)
			continue
		}
		uploads = append(uploads, uf)
		totalBytes += uf.Size
	}
	return uploads, skipped
}

func buildDiscordAttachmentFallbackPayload(payload map[string]any, files []discordUploadFile, deepLink string) map[string]any {
	fb := maps.Clone(payload)
	if fb == nil {
		fb = make(map[string]any)
	}
	delete(fb, "attachments")
	labels := make([]string, 0, len(files))
	for _, f := range files {
		labels = append(labels, fmt.Sprintf("%s (%s)", f.Name, formatByteSize(f.Size)))
	}
	note := fmt.Sprintf("\n\n*Could not attach file(s) to Discord (%s) — [Open in Fleet Console](%s)*", strings.Join(labels, ", "), deepLink)
	base, _ := fb["content"].(string)
	if maxBase := 2000 - len(note) - 3; maxBase <= 0 {
		fb["content"] = truncateText(strings.TrimSpace(note), 1995)
	} else {
		if len(base) > maxBase {
			base = truncateText(base, maxBase)
		}
		fb["content"] = strings.TrimSpace(base + note)
	}
	return fb
}
