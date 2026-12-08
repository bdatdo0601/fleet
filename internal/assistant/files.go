package assistant

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func resolveJailedPath(root, cleanRel, escapeMsg string) (string, error) {
	rootClean := filepath.Clean(root)
	rootReal, err := filepath.EvalSymlinks(rootClean)
	if err != nil {
		rootReal = rootClean
	}
	full := filepath.Join(rootClean, cleanRel)
	cur := full
	for {
		if resolved, rErr := filepath.EvalSymlinks(cur); rErr == nil {
			relCheck, relErr := filepath.Rel(rootReal, resolved)
			if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
				return "", newErr(escapeMsg, http.StatusForbidden)
			}
			return full, nil
		}
		if fi, lErr := os.Lstat(cur); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", newErr(escapeMsg, http.StatusForbidden)
		}
		if cur == rootClean {
			return full, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", newErr(escapeMsg, http.StatusForbidden)
		}
		cur = parent
	}
}

func isSafeInlineImageMIME(m string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(m, ";")[0]))
	switch base {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

// IsSafeInlinePreviewMIME reports whether mimeType is safe to serve inline (images excluding SVG, plus PDF).
func IsSafeInlinePreviewMIME(m string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(m, ";")[0]))
	return isSafeInlineImageMIME(base) || base == "application/pdf"
}

// SanitizeFileName normalizes an uploaded or sandbox filename to a safe single path segment.
func SanitizeFileName(name string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")
	base := filepath.Base(norm)
	if base == "" || base == "." || base == "/" || base == ".." {
		return "file.bin"
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	clean := strings.TrimLeft(b.String(), ". _")
	if clean == "" {
		return "file.bin"
	}
	if len(clean) > 120 {
		ext := filepath.Ext(clean)
		if len(ext) > 0 && len(ext) < 20 {
			clean = clean[:120-len(ext)] + ext
		} else {
			clean = clean[:120]
		}
	}
	return clean
}

var extraMIMEByExt = map[string]string{
	".aac":  "audio/aac",
	".csv":  "text/csv; charset=utf-8",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".flac": "audio/flac",
	".json": "application/json; charset=utf-8",
	".m4a":  "audio/mp4",
	".md":   "text/markdown; charset=utf-8",
	".mp3":  "audio/mpeg",
	".ogg":  "audio/ogg",
	".opus": "audio/opus",
	".pdf":  "application/pdf",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".wav":  "audio/wav",
	".webm": "audio/webm",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
}

func detectFileMIME(name, headerMIME string, sample []byte) string {
	ext := strings.ToLower(filepath.Ext(name))
	if m, ok := extraMIMEByExt[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	if cleanHdr := strings.TrimSpace(strings.Split(headerMIME, ";")[0]); cleanHdr != "" && cleanHdr != "application/octet-stream" {
		return cleanHdr
	}
	if len(sample) > 0 {
		return http.DetectContentType(sample)
	}
	return "application/octet-stream"
}

func fileWidgetEntry(f AssistantFile) map[string]any {
	return map[string]any{
		"id":         f.ID,
		"name":       f.Name,
		"mime_type":  f.MimeType,
		"size_bytes": f.SizeBytes,
		"url":        "/v1/assistant/files/" + f.ID,
		"is_image":   isSafeInlineImageMIME(f.MimeType),
		"direction":  f.Direction,
	}
}

func formatByteSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func (e *Engine) maxSandboxFileBytes() int64 {
	mb := e.Config().Sandbox.MaxFileMB
	if mb <= 0 {
		mb = DefaultSandboxMaxFileMB
	}
	return int64(mb) * 1024 * 1024
}

func (e *Engine) stageFileToSandboxIn(channelID, srcPath, fileName string) error {
	if e.sandbox == nil {
		return nil
	}
	root, err := e.sandbox.openWorkRoot(channelID)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := mkdirAllInRoot(root, "in"); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	dstRel := filepath.Join("in", SanitizeFileName(fileName))
	out, err := root.OpenFile(dstRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	maxBytes := e.maxSandboxFileBytes()
	n, cpErr := io.Copy(out, io.LimitReader(in, maxBytes+1))
	closeErr := out.Close()
	if cpErr != nil {
		_ = root.Remove(dstRel)
		return cpErr
	}
	if closeErr != nil {
		_ = root.Remove(dstRel)
		return closeErr
	}
	if maxBytes > 0 && n > maxBytes {
		_ = root.Remove(dstRel)
		return newErr(fmt.Sprintf("file exceeds %d MB limit", maxBytes/(1024*1024)), http.StatusRequestEntityTooLarge)
	}
	return nil
}

func copyFileReaderLimited(in io.Reader, dst string, maxBytes int64, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	n, cpErr := io.Copy(out, io.LimitReader(in, maxBytes+1))
	closeErr := out.Close()
	if cpErr != nil {
		_ = os.Remove(dst)
		return cpErr
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return closeErr
	}
	if maxBytes > 0 && n > maxBytes {
		_ = os.Remove(dst)
		return newErr(fmt.Sprintf("file exceeds %d MB limit", maxBytes/(1024*1024)), http.StatusRequestEntityTooLarge)
	}
	return nil
}

// SaveUploadedFile persists an uploaded channel file, enforces MaxFileMB, and stages a copy into /work/in/.
func (e *Engine) SaveUploadedFile(channelID, origName, headerMIME string, r io.Reader) (AssistantFile, error) {
	return e.SaveUploadedFileWithTopic(channelID, "", origName, headerMIME, r)
}

// SaveUploadedFileWithTopic persists an uploaded channel file, stages it in /work/in/, and records optional topic metadata.
func (e *Engine) SaveUploadedFileWithTopic(channelID, topicID, origName, headerMIME string, r io.Reader) (AssistantFile, error) {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	if _, err := e.store.GetChannel(channelID); err != nil {
		return AssistantFile{}, err
	}
	safeName := SanitizeFileName(origName)
	id := randomHexID("file")
	chDir := filepath.Join(e.filesDir, SanitizeFileName(channelID))
	if err := os.MkdirAll(chDir, 0o700); err != nil {
		return AssistantFile{}, err
	}
	dstPath := filepath.Join(chDir, id+"_"+safeName)
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return AssistantFile{}, err
	}
	maxBytes := e.maxSandboxFileBytes()
	n, cpErr := io.Copy(out, io.LimitReader(r, maxBytes+1))
	closeErr := out.Close()
	if cpErr != nil {
		_ = os.Remove(dstPath)
		return AssistantFile{}, cpErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return AssistantFile{}, closeErr
	}
	if n > maxBytes {
		_ = os.Remove(dstPath)
		return AssistantFile{}, newErr(fmt.Sprintf("file %q exceeds %d MB limit", safeName, e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	sample := readHeadSample(dstPath, 512)
	mimeType := detectFileMIME(safeName, headerMIME, sample)
	rec, err := e.store.CreateFile(AssistantFile{
		ID:          id,
		ChannelID:   channelID,
		Direction:   "upload",
		Name:        safeName,
		MimeType:    mimeType,
		SizeBytes:   n,
		StoragePath: dstPath,
	})
	if err != nil {
		_ = os.Remove(dstPath)
		return AssistantFile{}, err
	}
	if sErr := e.stageFileToSandboxIn(channelID, dstPath, safeName); sErr != nil {
		return AssistantFile{}, sErr
	}
	label := ""
	origBase := filepath.Base(strings.ReplaceAll(strings.TrimSpace(origName), `\`, "/"))
	if origBase != "" && origBase != "." && origBase != "/" && origBase != safeName {
		label = origBase
	}
	_ = e.store.UpsertSandboxFileMeta(channelID, "in/"+safeName, topicID, "upload", rec.ID, label)
	return rec, nil
}

func readHeadSample(path string, maxBytes int) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxBytes)
	n, _ := io.ReadFull(f, buf)
	return buf[:n]
}

// OpenStoredFile validates storage path containment and opens a stored AssistantFile for download/preview.
func (e *Engine) OpenStoredFile(id string) (AssistantFile, *os.File, error) {
	f, err := e.store.GetFile(id)
	if err != nil {
		return AssistantFile{}, nil, err
	}
	rootReal, err := filepath.EvalSymlinks(e.filesDir)
	if err != nil {
		rootReal = filepath.Clean(e.filesDir)
	}
	fileReal, err := filepath.EvalSymlinks(f.StoragePath)
	if err != nil {
		if os.IsNotExist(err) {
			return AssistantFile{}, nil, newErr("stored file missing on disk", http.StatusNotFound)
		}
		return AssistantFile{}, nil, err
	}
	rel, err := filepath.Rel(rootReal, fileReal)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return AssistantFile{}, nil, newErr("invalid stored file path", http.StatusForbidden)
	}
	fh, err := os.Open(fileReal)
	if err != nil {
		return AssistantFile{}, nil, err
	}
	return *f, fh, nil
}

// PublishSandboxFile copies a sandbox file into persistent storage and builds a downloadable files card widget.
func (e *Engine) PublishSandboxFile(channelID, sandboxRelPath, title string) (AssistantFile, WidgetPayload, error) {
	if e.sandbox == nil {
		return AssistantFile{}, WidgetPayload{}, newErr("sandbox unavailable", http.StatusServiceUnavailable)
	}
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	cleanRel, err := cleanWorkRelPath(sandboxRelPath)
	if err != nil {
		return AssistantFile{}, WidgetPayload{}, err
	}
	root, err := e.sandbox.openWorkRoot(channelID)
	if err != nil {
		return AssistantFile{}, WidgetPayload{}, err
	}
	defer func() { _ = root.Close() }()
	srcFile, err := root.Open(cleanRel)
	if err != nil {
		if os.IsNotExist(err) {
			return AssistantFile{}, WidgetPayload{}, newErr(fmt.Sprintf("sandbox file %q not found", sandboxRelPath), http.StatusNotFound)
		}
		return AssistantFile{}, WidgetPayload{}, err
	}
	defer func() { _ = srcFile.Close() }()
	info, err := srcFile.Stat()
	if err != nil {
		return AssistantFile{}, WidgetPayload{}, err
	}
	if info.IsDir() {
		return AssistantFile{}, WidgetPayload{}, newErr("cannot publish a directory", http.StatusBadRequest)
	}
	maxBytes := e.maxSandboxFileBytes()
	if info.Size() > maxBytes {
		return AssistantFile{}, WidgetPayload{}, newErr(fmt.Sprintf("file %q exceeds %d MB limit", filepath.Base(cleanRel), e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	safeName := SanitizeFileName(filepath.Base(cleanRel))
	id := randomHexID("file")
	chDir := filepath.Join(e.filesDir, SanitizeFileName(channelID))
	if err := os.MkdirAll(chDir, 0o700); err != nil {
		return AssistantFile{}, WidgetPayload{}, err
	}
	dstPath := filepath.Join(chDir, id+"_"+safeName)
	if err := copyFileReaderLimited(srcFile, dstPath, maxBytes, 0o600); err != nil {
		return AssistantFile{}, WidgetPayload{}, err
	}
	sample := readHeadSample(dstPath, 512)
	mimeType := detectFileMIME(safeName, "", sample)
	rec, err := e.store.CreateFile(AssistantFile{
		ID:          id,
		ChannelID:   channelID,
		Direction:   "generated",
		Name:        safeName,
		MimeType:    mimeType,
		SizeBytes:   info.Size(),
		StoragePath: dstPath,
	})
	if err != nil {
		_ = os.Remove(dstPath)
		return AssistantFile{}, WidgetPayload{}, err
	}
	widget := WidgetPayload{
		Kind:  "files",
		Title: cmp.Or(strings.TrimSpace(title), "Generated File"),
		Data:  map[string]any{"files": []any{fileWidgetEntry(rec)}},
	}
	return rec, widget, nil
}

// SandboxWorkspaceListing reports files currently staged inside a channel's /work workspace.
type SandboxWorkspaceListing struct {
	Channel       string            `json:"channel"`
	TopicID       string            `json:"topic_id,omitempty"`
	Enabled       bool              `json:"enabled"`
	RetentionDays int               `json:"retention_days"`
	TotalBytes    int64             `json:"total_bytes"`
	In            []SandboxFileInfo `json:"in"`
	Out           []SandboxFileInfo `json:"out"`
	Root          []SandboxFileInfo `json:"root"`
}

// ImportVaultFileToSandbox copies a vault file into channel persistent storage and stages it in /work/in/.
func (e *Engine) ImportVaultFileToSandbox(channelID, topicID, vaultName, vaultPath string) (AssistantFile, error) {
	if strings.TrimSpace(vaultPath) == "" {
		return AssistantFile{}, newErr("vault_path is required", http.StatusBadRequest)
	}
	v, mount, err := e.ResolveVault(vaultName)
	if err != nil {
		return AssistantFile{}, err
	}
	data, err := v.ReadFileBytes(vaultPath, e.maxSandboxFileBytes())
	if err != nil {
		return AssistantFile{}, err
	}
	rec, err := e.SaveUploadedFileWithTopic(channelID, topicID, filepath.Base(vaultPath), "", bytes.NewReader(data))
	if err != nil {
		return AssistantFile{}, err
	}
	vaultLabel := cmp.Or(mount.Name, strings.TrimSpace(vaultName), "agent") + ":" + strings.TrimSpace(vaultPath)
	_ = e.store.UpsertSandboxFileMeta(channelID, "in/"+rec.Name, topicID, "vault", rec.ID, vaultLabel)
	return rec, nil
}

func enrichWorkspaceItems(items []SandboxFileInfo, metaMap map[string]SandboxFileMeta) {
	for i := range items {
		m, ok := metaMap[items[i].Path]
		if !ok {
			continue
		}
		items[i].TopicID = m.TopicID
		items[i].TopicSlug = m.TopicSlug
		items[i].TopicTitle = m.TopicTitle
		items[i].TopicStatus = m.TopicStatus
		items[i].Source = m.Source
		items[i].Label = m.Label
	}
}

func filterWorkspaceItemsByTopic(items []SandboxFileInfo, topicFilter string) []SandboxFileInfo {
	if topicFilter == "" {
		return items
	}
	out := make([]SandboxFileInfo, 0, len(items))
	for _, it := range items {
		if topicFilter == "__unassigned__" {
			if it.TopicID == "" {
				out = append(out, it)
			}
			continue
		}
		if it.TopicID == topicFilter {
			out = append(out, it)
		}
	}
	return out
}

// ListSandboxWorkspace returns files inside /work/in, /work/out, and /work root for channelID, optionally filtered by topicFilter.
func (e *Engine) ListSandboxWorkspace(channelID, topicFilter string) (SandboxWorkspaceListing, error) {
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanFilter := strings.TrimSpace(topicFilter)
	cfg := e.Config()
	res := SandboxWorkspaceListing{
		Channel:       ch,
		TopicID:       cleanFilter,
		Enabled:       cfg.Sandbox.Enabled && e.sandbox != nil,
		RetentionDays: effectiveSandboxRetentionDays(cfg.Sandbox),
		In:            []SandboxFileInfo{},
		Out:           []SandboxFileInfo{},
		Root:          []SandboxFileInfo{},
	}
	if e.sandbox == nil {
		return res, nil
	}
	inFiles, err := e.sandbox.ListWorkSubdirFiles(ch, "in")
	if err != nil {
		return res, err
	}
	outFiles, err := e.sandbox.ListWorkSubdirFiles(ch, "out")
	if err != nil {
		return res, err
	}
	rootFiles, err := e.sandbox.ListFiles(ch, ".")
	if err != nil {
		return res, err
	}
	var filteredRoot []SandboxFileInfo
	for _, item := range rootFiles {
		if item.IsDir && (item.Path == "in" || item.Path == "out") {
			continue
		}
		filteredRoot = append(filteredRoot, item)
	}

	metaMap, _ := e.store.ListSandboxFileMeta(ch)
	enrichWorkspaceItems(inFiles, metaMap)
	enrichWorkspaceItems(outFiles, metaMap)
	enrichWorkspaceItems(filteredRoot, metaMap)

	existingPaths := make(map[string]struct{}, len(inFiles)+len(outFiles)+len(filteredRoot))
	for _, item := range inFiles {
		existingPaths[item.Path] = struct{}{}
	}
	for _, item := range outFiles {
		existingPaths[item.Path] = struct{}{}
	}
	for _, item := range filteredRoot {
		existingPaths[item.Path] = struct{}{}
	}
	_ = e.store.PruneSandboxFileMetaMissing(ch, existingPaths)

	res.In = filterWorkspaceItemsByTopic(inFiles, cleanFilter)
	res.Out = filterWorkspaceItemsByTopic(outFiles, cleanFilter)
	if filteredRoot != nil {
		res.Root = filterWorkspaceItemsByTopic(filteredRoot, cleanFilter)
	}
	for _, item := range res.In {
		res.TotalBytes += item.SizeBytes
	}
	for _, item := range res.Out {
		res.TotalBytes += item.SizeBytes
	}
	for _, item := range res.Root {
		if !item.IsDir {
			res.TotalBytes += item.SizeBytes
		}
	}
	return res, nil
}

// OpenSandboxFile opens a regular file inside a channel's /work workspace for preview or download.
func (e *Engine) OpenSandboxFile(channelID, relPath string) (name, mimeType string, fh *os.File, err error) {
	if e.sandbox == nil {
		return "", "", nil, newErr("sandbox unavailable", http.StatusServiceUnavailable)
	}
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanRel, err := cleanWorkRelPath(relPath)
	if err != nil {
		return "", "", nil, err
	}
	root, err := e.sandbox.openWorkRoot(ch)
	if err != nil {
		return "", "", nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(cleanRel)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", nil, newErr(fmt.Sprintf("sandbox file %q not found", relPath), http.StatusNotFound)
		}
		if strings.Contains(err.Error(), "escapes from") {
			return "", "", nil, newErr("symlink escapes sandbox /work", http.StatusForbidden)
		}
		return "", "", nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return "", "", nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		return "", "", nil, newErr("cannot download a directory", http.StatusBadRequest)
	}
	var headBuf [512]byte
	n, _ := io.ReadFull(f, headBuf[:])
	if _, sErr := f.Seek(0, io.SeekStart); sErr != nil {
		_ = f.Close()
		return "", "", nil, sErr
	}
	fileName := filepath.Base(cleanRel)
	detected := detectFileMIME(fileName, "", headBuf[:n])
	return fileName, detected, f, nil
}

// DeleteSandboxFile removes a single regular file strictly inside /work/in/ or /work/out/.
func (e *Engine) DeleteSandboxFile(channelID, relPath string) error {
	if e.sandbox == nil {
		return newErr("sandbox unavailable", http.StatusServiceUnavailable)
	}
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	absPath, cleanRel, err := e.sandbox.ResolveWorkPath(ch, relPath)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(cleanRel, "in/") && !strings.HasPrefix(cleanRel, "out/") {
		return newErr("only files inside in/ or out/ can be deleted", http.StatusForbidden)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return newErr(fmt.Sprintf("sandbox file %q not found", relPath), http.StatusNotFound)
		}
		return err
	}
	if info.IsDir() {
		return newErr("cannot delete a directory", http.StatusBadRequest)
	}
	if err := os.Remove(absPath); err != nil {
		return err
	}
	if workDir, wErr := e.sandbox.WorkDir(ch); wErr == nil {
		sub := "in"
		if strings.HasPrefix(cleanRel, "out/") {
			sub = "out"
		}
		pruneEmptyParentDirs(filepath.Join(workDir, sub), filepath.Dir(absPath))
	}
	_ = e.store.DeleteSandboxFileMeta(ch, cleanRel)
	return nil
}

// CleanupSandboxWorkspace removes stale, input, output, or topic-scoped files from a channel's /work workspace.
func (e *Engine) CleanupSandboxWorkspace(channelID, scope, topicID string, olderThanDays int) (SandboxCleanupStats, error) {
	if e.sandbox == nil {
		return SandboxCleanupStats{}, newErr("sandbox unavailable", http.StatusServiceUnavailable)
	}
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanScope := strings.ToLower(cmp.Or(strings.TrimSpace(scope), "stale"))
	switch cleanScope {
	case "stale":
		days := olderThanDays
		if days <= 0 {
			days = effectiveSandboxRetentionDays(e.Config().Sandbox)
		}
		if days <= 0 {
			days = DefaultSandboxRetentionDays
		}
		stats, removed := e.sandbox.PruneOldFiles(time.Now(), time.Duration(days)*24*time.Hour, ch)
		for rmCh, rels := range removed {
			_ = e.store.DeleteSandboxFileMeta(rmCh, rels...)
		}
		return stats, nil
	case "in":
		stats, err := e.sandbox.ClearWorkSubdirs(ch, true, false)
		if err != nil {
			return stats, err
		}
		_ = e.store.DeleteSandboxFileMetaByPrefix(ch, "in/")
		return stats, nil
	case "out":
		stats, err := e.sandbox.ClearWorkSubdirs(ch, false, true)
		if err != nil {
			return stats, err
		}
		_ = e.store.DeleteSandboxFileMetaByPrefix(ch, "out/")
		return stats, nil
	case "all":
		stats, err := e.sandbox.ClearWorkSubdirs(ch, true, true)
		if err != nil {
			return stats, err
		}
		_ = e.store.DeleteSandboxFileMetaByPrefix(ch, "in/")
		_ = e.store.DeleteSandboxFileMetaByPrefix(ch, "out/")
		return stats, nil
	case "topic":
		return e.cleanupSandboxTopicFiles(ch, topicID)
	default:
		return SandboxCleanupStats{}, newErr(fmt.Sprintf("invalid cleanup scope %q (expected stale, in, out, all, or topic)", scope), http.StatusBadRequest)
	}
}

func (e *Engine) cleanupSandboxTopicFiles(ch, topicID string) (SandboxCleanupStats, error) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" {
		return SandboxCleanupStats{}, newErr("topic_id is required when scope=topic", http.StatusBadRequest)
	}
	metaMap, err := e.store.ListSandboxFileMeta(ch)
	if err != nil {
		return SandboxCleanupStats{}, err
	}
	workDir, wErr := e.sandbox.WorkDir(ch)
	var stats SandboxCleanupStats
	stats.ChannelsScanned = 1
	var removedRels []string
	for rel, m := range metaMap {
		if m.TopicID != cleanTopic || (!strings.HasPrefix(rel, "in/") && !strings.HasPrefix(rel, "out/")) {
			continue
		}
		absPath, cleanRel, rErr := e.sandbox.ResolveWorkPath(ch, rel)
		if rErr != nil {
			continue
		}
		info, sErr := os.Stat(absPath)
		if sErr != nil {
			if os.IsNotExist(sErr) {
				removedRels = append(removedRels, cleanRel)
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		if rmErr := os.Remove(absPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return stats, rmErr
		}
		stats.RemovedFiles++
		stats.RemovedBytes += info.Size()
		removedRels = append(removedRels, cleanRel)
		if wErr == nil {
			sub := "in"
			if strings.HasPrefix(cleanRel, "out/") {
				sub = "out"
			}
			stats.RemovedDirs += pruneEmptyParentDirs(filepath.Join(workDir, sub), filepath.Dir(absPath))
		}
	}
	if len(removedRels) > 0 {
		_ = e.store.DeleteSandboxFileMeta(ch, removedRels...)
	}
	return stats, nil
}
