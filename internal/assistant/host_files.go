package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func hostFileToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("host_list_dir", "List files and subdirectories inside a configured host_access mount (read-only inspection; secret paths are hidden).", schemaObj(map[string]any{
			"mount":       strProp("Configured host_access mount name"),
			"path":        strProp("Optional relative path inside the mount (default \".\")"),
			"max_entries": intProp("Max entries to return (default 100, max 500)"),
		}, "mount")),
		makeToolSpec("host_read_file", "Read UTF-8 text from a file inside a configured host_access mount (secret paths and binary files are blocked).", schemaObj(map[string]any{
			"mount":      strProp("Configured host_access mount name"),
			"path":       strProp("Relative file path inside the mount"),
			"max_bytes":  intProp("Max bytes to read (default 65536, max 262144)"),
			"start_line": intProp("Optional 1-based start line"),
			"end_line":   intProp("Optional 1-based inclusive end line"),
		}, "mount", "path")),
		makeToolSpec("host_edit_file", "Replace exact text inside a file in a read_write host_access mount (direct user chat only; always requires HITL approval).", schemaObj(map[string]any{
			"mount":       strProp("Configured read_write host_access mount name"),
			"path":        strProp("Relative file path inside the mount"),
			"old_text":    strProp("Exact existing text to replace"),
			"new_text":    strProp("Replacement text"),
			"replace_all": boolProp("Replace all occurrences instead of requiring a single unique match"),
			"reason":      strProp("Short reason shown in the approval card"),
		}, "mount", "path", "old_text", "new_text")),
		makeToolSpec("host_write_file", "Write or create a UTF-8 text file inside a read_write host_access mount (direct user chat only; always requires HITL approval).", schemaObj(map[string]any{
			"mount":       strProp("Configured read_write host_access mount name"),
			"path":        strProp("Relative file path inside the mount"),
			"content":     strProp("Full UTF-8 file contents"),
			"create_only": boolProp("Fail with 409 if the target file already exists"),
			"reason":      strProp("Short reason shown in the approval card"),
		}, "mount", "path", "content")),
	}
}

func (e *Engine) scrubKnownSecrets(text string) string {
	if text == "" {
		return text
	}
	e.cfgMu.RLock()
	cfg := e.cfg
	cachedKey := e.cachedKey
	e.cfgMu.RUnlock()

	secrets := []string{
		cfg.APIKey,
		cachedKey,
		ResolveOPToken(e.opTokenPath),
		cfg.Embeddings.APIKey,
	}
	for _, srv := range cfg.MCPServers {
		for _, v := range srv.Env {
			secrets = append(secrets, v)
		}
		for _, v := range srv.Headers {
			secrets = append(secrets, v)
		}
		if srv.OAuth != nil && srv.OAuth.ClientSecret != "" {
			secrets = append(secrets, srv.OAuth.ClientSecret)
		}
	}
	out := text
	for _, sec := range secrets {
		if sec != "" {
			out = scrubSecret(out, sec)
		}
	}
	return out
}

func findHostMount(cfg HostAccessConfig, name string) (HostPathMount, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return HostPathMount{}, newErr("host mount name is required", http.StatusBadRequest)
	}
	for _, m := range cfg.Paths {
		if strings.EqualFold(m.Name, want) {
			return m, nil
		}
	}
	return HostPathMount{}, newErr(fmt.Sprintf("unknown host_access mount %q", want), http.StatusNotFound)
}

func cleanRelativeHostPath(raw string, allowDot bool) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", newErr("invalid host path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		if allowDot {
			return ".", nil
		}
		return "", newErr("path is required", http.StatusBadRequest)
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("path must be relative inside the host mount", http.StatusBadRequest)
	}
	clean := filepath.Clean(trimmed)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", newErr("path escapes host mount", http.StatusBadRequest)
	}
	if clean == "." && !allowDot {
		return "", newErr("file path is required", http.StatusBadRequest)
	}
	return filepath.ToSlash(clean), nil
}

func resolveHostMountPath(cfg HostAccessConfig, stateRoot, mountName, rawRel string, requireWrite, allowDir bool) (HostPathMount, string, string, error) {
	m, err := findHostMount(cfg, mountName)
	if err != nil {
		return HostPathMount{}, "", "", err
	}
	if requireWrite && m.Mode != HostPathModeReadWrite {
		return HostPathMount{}, "", "", newErr(fmt.Sprintf("host_access mount %q is read_only", m.Name), http.StatusForbidden)
	}
	cleanRel, err := cleanRelativeHostPath(rawRel, allowDir)
	if err != nil {
		return HostPathMount{}, "", "", err
	}
	root := ResolveVaultRoot(m.Path, "")
	denied := hostDeniedPaths(stateRoot)
	if isDeniedHostPath(root, denied) {
		return HostPathMount{}, "", "", newErr(fmt.Sprintf("host_access mount %q is blocked by secret policy", m.Name), http.StatusForbidden)
	}
	full, err := resolveJailedPath(root, filepath.FromSlash(cleanRel), "symlink escapes host mount")
	if err != nil {
		return HostPathMount{}, "", "", err
	}
	if isDeniedHostPath(full, denied) {
		return HostPathMount{}, "", "", newErr("access to protected secret path is denied", http.StatusForbidden)
	}
	if !allowDir && !matchesHostInclude(cleanRel, m.Include) {
		return HostPathMount{}, "", "", newErr(fmt.Sprintf("path %q does not match include patterns for mount %q", cleanRel, m.Name), http.StatusForbidden)
	}
	return m, cleanRel, full, nil
}

func openHostMountRoot(cfg HostAccessConfig, stateRoot, mountName, rawRel string, requireWrite, allowDir bool) (HostPathMount, string, string, *os.Root, string, error) {
	m, cleanRel, full, err := resolveHostMountPath(cfg, stateRoot, mountName, rawRel, requireWrite, allowDir)
	if err != nil {
		return HostPathMount{}, "", "", nil, "", err
	}
	rootDir := ResolveVaultRoot(m.Path, "")
	root, rErr := os.OpenRoot(rootDir)
	if rErr != nil {
		if errors.Is(rErr, os.ErrNotExist) {
			return HostPathMount{}, "", "", nil, "", newErr(fmt.Sprintf("host_access mount %q directory not found", m.Name), http.StatusNotFound)
		}
		return HostPathMount{}, "", "", nil, "", rErr
	}
	return m, cleanRel, full, root, filepath.FromSlash(cleanRel), nil
}

func writeFileInRootAtomic(root *os.Root, relOS string, data []byte, perm os.FileMode) error {
	parent := filepath.Dir(relOS)
	if parent != "." && parent != "" {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmpName := "." + filepath.Base(relOS) + ".tmp." + hex.EncodeToString(rnd[:])
	tmpRel := tmpName
	if parent != "." && parent != "" {
		tmpRel = filepath.Join(parent, tmpName)
	}
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.Remove(tmpRel)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpRel, relOS); err != nil {
		return err
	}
	ok = true
	return nil
}

func ensureDirectChatHostTool(tctx *toolExecContext) error {
	if tctx == nil || tctx.DisableHostTools || !isDirectChatSource(tctx.Source) {
		return newErr("host tools are not available in background turns", http.StatusForbidden)
	}
	return nil
}

func (e *Engine) dispatchHostTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	if name == "host_request_path_access" {
		return e.execHostRequestPathAccessTool(ctx, args, rawArgs, tctx)
	}
	if !tctx.Config.HostAccess.Enabled {
		return nil, newErr("host_access is disabled; enable it in Assistant Settings", http.StatusForbidden)
	}
	switch name {
	case "host_list_dir":
		return e.execHostListDirTool(args, tctx)
	case "host_read_file":
		return e.execHostReadFileTool(args, tctx)
	case "host_edit_file":
		return e.execHostEditFileTool(args, rawArgs, tctx)
	case "host_write_file":
		return e.execHostWriteFileTool(args, rawArgs, tctx)
	case "host_exec":
		return e.execHostExecTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown host tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execHostListDirTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	m, cleanRel, full, root, relOS, err := openHostMountRoot(tctx.Config.HostAccess, e.stateRoot, strArg(args, "mount"), strArg(args, "path"), false, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(relOS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newErr(fmt.Sprintf("host directory %s:%s not found", m.Name, cleanRel), http.StatusNotFound)
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, newErr(fmt.Sprintf("%s:%s is not a directory", m.Name, cleanRel), http.StatusBadRequest)
	}
	dirF, err := root.Open(relOS)
	if err != nil {
		return nil, err
	}
	entries, rErr := dirF.ReadDir(-1)
	_ = dirF.Close()
	if rErr != nil {
		return nil, rErr
	}
	maxEntries := min(max(intArg(args, "max_entries", 100), 1), 500)
	denied := hostDeniedPaths(e.stateRoot)
	type hostDirEntry struct {
		Path      string `json:"path"`
		IsDir     bool   `json:"is_dir,omitempty"`
		SizeBytes int64  `json:"size_bytes"`
	}
	items := make([]hostDirEntry, 0, min(len(entries), maxEntries))
	for _, ent := range entries {
		childAbs := filepath.Join(full, ent.Name())
		if isDeniedHostPath(childAbs, denied) {
			continue
		}
		childRel := ent.Name()
		if cleanRel != "." {
			childRel = cleanRel + "/" + ent.Name()
		}
		if !ent.IsDir() && !matchesHostInclude(childRel, m.Include) {
			continue
		}
		var size int64
		if fi, fErr := ent.Info(); fErr == nil {
			size = fi.Size()
		}
		items = append(items, hostDirEntry{
			Path:      childRel,
			IsDir:     ent.IsDir(),
			SizeBytes: size,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	truncated := len(items) > maxEntries
	if truncated {
		items = items[:maxEntries]
	}
	return map[string]any{
		"mount":     m.Name,
		"path":      cleanRel,
		"mode":      m.Mode,
		"entries":   items,
		"truncated": truncated,
	}, nil
}

func sliceTextLines(text string, startLine, endLine int) (string, int, int, int, error) {
	lines := strings.Split(text, "\n")
	total := len(lines)
	if startLine <= 0 {
		startLine = 1
	}
	if startLine > total {
		return "", startLine, endLine, total, newErr(fmt.Sprintf("start_line %d exceeds file line count %d", startLine, total), http.StatusBadRequest)
	}
	if endLine <= 0 || endLine > total {
		endLine = total
	}
	if endLine < startLine {
		return "", startLine, endLine, total, newErr("end_line must be >= start_line", http.StatusBadRequest)
	}
	return strings.Join(lines[startLine-1:endLine], "\n"), startLine, endLine, total, nil
}

func (e *Engine) execHostReadFileTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	m, cleanRel, _, root, relOS, err := openHostMountRoot(tctx.Config.HostAccess, e.stateRoot, strArg(args, "mount"), strArg(args, "path"), false, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(relOS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newErr(fmt.Sprintf("host file %s:%s not found", m.Name, cleanRel), http.StatusNotFound)
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, newErr(fmt.Sprintf("%s:%s is a directory", m.Name, cleanRel), http.StatusBadRequest)
	}
	maxBytes := min(max(intArg(args, "max_bytes", DefaultHostReadMaxBytes), 1), MaxHostReadBytes)
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(data[:min(512, len(data))], 0) >= 0 {
		return nil, newErr("binary file cannot be read as UTF-8 text", http.StatusBadRequest)
	}
	truncated := len(data) > maxBytes
	if truncated {
		data = data[:maxBytes]
	}
	text := string(data)
	startLine := intArg(args, "start_line", 0)
	endLine := intArg(args, "end_line", 0)
	res := map[string]any{
		"mount":      m.Name,
		"path":       cleanRel,
		"size_bytes": info.Size(),
		"truncated":  truncated,
	}
	if startLine > 0 || endLine > 0 {
		sliced, sl, el, total, sErr := sliceTextLines(text, startLine, endLine)
		if sErr != nil {
			return nil, sErr
		}
		text = sliced
		res["start_line"] = sl
		res["end_line"] = el
		res["total_lines"] = total
	}
	res["content"] = e.scrubKnownSecrets(text)
	return res, nil
}

func readEditableHostFile(root *os.Root, relOS string) (string, os.FileMode, error) {
	f, err := root.Open(relOS)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, newErr("host file not found", http.StatusNotFound)
		}
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if info.IsDir() {
		return "", 0, newErr("target path is a directory", http.StatusBadRequest)
	}
	if info.Size() > MaxHostWriteBytes {
		return "", 0, newErr(fmt.Sprintf("file exceeds %d KB edit limit", MaxHostWriteBytes/1024), http.StatusRequestEntityTooLarge)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxHostWriteBytes+1))
	if err != nil {
		return "", 0, err
	}
	if int64(len(raw)) > MaxHostWriteBytes {
		return "", 0, newErr(fmt.Sprintf("file exceeds %d KB edit limit", MaxHostWriteBytes/1024), http.StatusRequestEntityTooLarge)
	}
	if bytes.IndexByte(raw[:min(512, len(raw))], 0) >= 0 {
		return "", 0, newErr("binary file cannot be edited as UTF-8 text", http.StatusBadRequest)
	}
	return string(raw), info.Mode().Perm(), nil
}

func (e *Engine) execHostEditFileTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	m, cleanRel, _, root, relOS, err := openHostMountRoot(tctx.Config.HostAccess, e.stateRoot, strArg(args, "mount"), strArg(args, "path"), true, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	oldText, _ := args["old_text"].(string)
	newText, _ := args["new_text"].(string)
	if oldText == "" {
		return nil, newErr("old_text is required", http.StatusBadRequest)
	}
	content, perm, err := readEditableHostFile(root, relOS)
	if err != nil {
		return nil, err
	}
	count := strings.Count(content, oldText)
	if count == 0 {
		return nil, newErr("old_text not found in host file", http.StatusBadRequest)
	}
	replaceAll := boolArg(args, "replace_all")
	if count > 1 && !replaceAll {
		return nil, newErr(fmt.Sprintf("old_text matched %d times; provide more context or set replace_all=true", count), http.StatusConflict)
	}
	summary := fmt.Sprintf("Edit host file %s:%s (%d replacement(s))", m.Name, cleanRel, count)
	if reason := strArg(args, "reason"); reason != "" {
		summary += " — " + truncateText(reason, 80)
	}
	if err := e.checkToolHITL(tctx, "host_write", "host_edit_file", summary, cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	var updated string
	if replaceAll {
		updated = strings.ReplaceAll(content, oldText, newText)
	} else {
		updated = strings.Replace(content, oldText, newText, 1)
	}
	if err := writeFileInRootAtomic(root, relOS, []byte(updated), perm); err != nil {
		return nil, err
	}
	return map[string]any{
		"mount":        m.Name,
		"path":         cleanRel,
		"status":       "updated",
		"replacements": count,
		"bytes_before": len(content),
		"bytes_after":  len(updated),
	}, nil
}

func (e *Engine) execHostWriteFileTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	m, cleanRel, _, root, relOS, err := openHostMountRoot(tctx.Config.HostAccess, e.stateRoot, strArg(args, "mount"), strArg(args, "path"), true, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	content, ok := args["content"].(string)
	if !ok {
		return nil, newErr("content is required", http.StatusBadRequest)
	}
	if len(content) > MaxHostWriteBytes {
		return nil, newErr(fmt.Sprintf("content exceeds %d KB write limit", MaxHostWriteBytes/1024), http.StatusRequestEntityTooLarge)
	}
	createOnly := boolArg(args, "create_only")
	perm := os.FileMode(0o644)
	existed := false
	if info, sErr := root.Stat(relOS); sErr == nil {
		if info.IsDir() {
			return nil, newErr("target path is a directory", http.StatusBadRequest)
		}
		if createOnly {
			return nil, newErr(fmt.Sprintf("host file %s:%s already exists and create_only=true", m.Name, cleanRel), http.StatusConflict)
		}
		existed = true
		perm = info.Mode().Perm()
	} else if !errors.Is(sErr, os.ErrNotExist) {
		return nil, sErr
	}
	verb := "Write"
	if !existed {
		verb = "Create"
	}
	summary := fmt.Sprintf("%s host file %s:%s (%d bytes)", verb, m.Name, cleanRel, len(content))
	if reason := strArg(args, "reason"); reason != "" {
		summary += " — " + truncateText(reason, 80)
	}
	if err := e.checkToolHITL(tctx, "host_write", "host_write_file", summary, cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	if err := writeFileInRootAtomic(root, relOS, []byte(content), perm); err != nil {
		return nil, err
	}
	return map[string]any{
		"mount":      m.Name,
		"path":       cleanRel,
		"status":     "written",
		"size_bytes": len(content),
		"created":    !existed,
	}, nil
}
