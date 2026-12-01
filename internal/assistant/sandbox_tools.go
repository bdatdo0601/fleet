package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func buildSandboxPromptSection(cfg Config) string {
	if !cfg.Sandbox.Enabled {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Sandboxed Computer (/work)\n")
	b.WriteString("- Use `sandbox_*` tools for reading, analyzing, converting, or generating files (PDF, DOCX, XLSX, PPTX, CSV, static chart image files, OCR, archives); use `render_widget` for inline interactive Generative UI charts in `#chat`. Do NOT use `fleet_spawn_agent` for document/file tasks.\n")
	b.WriteString("- Uploaded chat attachments are staged in `/work/in/`. Write generated deliverables to `/work/out/` and call `sandbox_publish_file` so the user receives a downloadable card/preview in `#chat`.\n")
	b.WriteString("- Pre-installed offline tools: Python 3 (`pypdf`, `pdfplumber`, `pymupdf`, `weasyprint`, `reportlab`, `python-docx`, `openpyxl`, `python-pptx`, `pandas`, `duckdb`, `matplotlib`, `pillow`, `tabulate`), Bun TypeScript (`bun`), `pandoc`, `poppler-utils` (`pdftotext`, `pdftoppm`), `tesseract`, `sqlite3`, `jq`, `ripgrep`, `uv`.\n")
	b.WriteString("- Visual media inspection: use `sandbox_view_media` to visually inspect PNG/JPEG/WebP/GIF images, render PDF pages (e.g. scanned receipts, charts, tables), or extract video keyframes into your vision context.\n")
	if len(cfg.Sandbox.Profiles) > 0 {
		fmt.Fprintf(&b, "- Enabled sandbox profiles: [%s]\n", strings.Join(cfg.Sandbox.Profiles, ", "))
		for _, p := range cfg.Sandbox.Profiles {
			switch p {
			case "browser":
				b.WriteString("  - `browser`: `/usr/bin/chromium` + `playwright` installed (always launch Chromium with `--no-sandbox --disable-dev-shm-usage`).\n")
			case "office":
				b.WriteString("  - `office`: LibreOffice installed (`libreoffice --headless --convert-to pdf` for `.docx`/`.xlsx`/`.pptx`).\n")
			case "media":
				b.WriteString("  - `media`: `ffmpeg` installed for audio/video conversion and frame extraction.\n")
			}
		}
	}
	if len(cfg.Sandbox.ExtraAptPackages) > 0 || len(cfg.Sandbox.ExtraPipPackages) > 0 {
		fmt.Fprintf(&b, "- Extra installed packages: apt=[%s] pip=[%s]\n",
			strings.Join(cfg.Sandbox.ExtraAptPackages, ", "),
			strings.Join(cfg.Sandbox.ExtraPipPackages, ", "))
	}
	b.WriteString("- Sandbox runs offline by default; set `internet=true` (with `allowed_hosts` and `reason`) only when external network access is required (triggers user approval). If a needed package is missing, call `sandbox_install_packages` (user approves once and it is permanently baked into the sandbox image).\n")
	return b.String()
}

func sandboxLifecycleToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("sandbox_install_packages", "Request one-time human approval to permanently add Debian apt or Python pip packages to the isolated Linux sandbox micro-VM image and rebuild it (for sandbox_exec/code_exec tasks only — NOT for macOS host CLI/package installs, which require fleet_spawn_agent on the lighthouse).", schemaObj(map[string]any{
			"apt_packages": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Debian apt package names"},
			"pip_packages": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "PyPI package specifiers"},
			"reason":       strProp("Why these packages are needed"),
		})),
		makeToolSpec("sandbox_reset", "Destroy and reset the channel sandbox micro-VM back to a clean state.", schemaObj(map[string]any{
			"clear_output": boolProp("Also clear /work/out/"),
		})),
	}
}

func sandboxToolSpecs() []ToolSpec {
	specs := []ToolSpec{
		makeToolSpec("sandbox_exec", "Run a Python or shell script/command inside the channel's isolated sandbox micro-VM (/work). Offline by default; internet=true triggers human approval.", schemaObj(map[string]any{
			"script":        strProp("Inline script body to execute (preferred for multi-line Python/sh)"),
			"command":       strProp("Shell command to execute via sh -c (alternative to script)"),
			"lang":          strProp("python (default) or sh"),
			"workdir":       strProp("Relative working directory inside /work (default .)"),
			"timeout_sec":   intProp("Execution timeout in seconds (default 30, max 300)"),
			"internet":      boolProp("Request approval-gated HTTP/HTTPS egress proxy for this run"),
			"allowed_hosts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional public hostnames/wildcards allowed when internet=true"},
			"reason":        strProp("Short reason shown to the user if approval is required"),
		})),
		makeToolSpec("sandbox_list_files", "List files and directories inside sandbox /work (or a subfolder such as in or out).", schemaObj(map[string]any{
			"dir": strProp("Relative directory inside /work (default \".\")"),
		})),
		makeToolSpec("sandbox_read_file", "Read UTF-8 text from a file inside sandbox /work.", schemaObj(map[string]any{
			"path":      strProp("Path inside /work (e.g. out/summary.txt)"),
			"max_bytes": intProp("Max bytes to read (default 65536)"),
		}, "path")),
		makeToolSpec("sandbox_view_media", "Visually inspect an image, PDF (rendered via pdftoppm), or video (keyframes via ffmpeg) inside sandbox /work by attaching rendered images to your vision context.", schemaObj(map[string]any{
			"path":       strProp("Path inside /work (e.g. in/invoice.pdf, out/chart.png, in/clip.mp4)"),
			"pages":      strProp("For PDFs: 1-based page numbers/ranges (e.g. \"1\", \"1-3\", \"2,4\"; default \"1-2\", max 4 pages)"),
			"dpi":        intProp("For PDFs: render DPI (default 150, range 72-220)"),
			"timestamps": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "For videos: timestamps (e.g. [\"00:00:01\", \"00:00:05\"], max 4 frames)"},
		}, "path")),
		makeToolSpec("sandbox_write_file", "Write UTF-8 text to a file inside sandbox /work.", schemaObj(map[string]any{
			"path":    strProp("Path inside /work (e.g. script.py or out/notes.md)"),
			"content": strProp("File text content"),
		}, "path", "content")),
		makeToolSpec("sandbox_publish_file", "Publish a generated file from sandbox /work (e.g. out/report.pdf) as a downloadable card/preview in #chat.", schemaObj(map[string]any{
			"path":  strProp("Relative or /work-prefixed path of the generated file"),
			"title": strProp("Optional card title"),
		}, "path")),
		makeToolSpec("sandbox_vault_bridge", "Copy a file between an Obsidian vault and sandbox /work (export respects vault write/approval policies).", schemaObj(map[string]any{
			"action":       strProp("import (vault -> /work/in) or export (/work -> vault)"),
			"vault":        strProp("Vault name (default \"agent\")"),
			"vault_path":   strProp("Relative path inside the Obsidian vault"),
			"sandbox_path": strProp("Path inside sandbox /work (required for export; optional for import)"),
		}, "action", "vault_path")),
	}
	return append(specs, sandboxLifecycleToolSpecs()...)
}

func (e *Engine) dispatchSandboxTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if !tctx.Config.Sandbox.Enabled {
		return nil, newErr("sandbox is disabled; enable it in Assistant Settings", http.StatusBadRequest)
	}
	if strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return nil, newErr("sandbox is disabled for this turn", http.StatusBadRequest)
	}
	if e.sandbox == nil {
		return nil, newErr("sandbox manager unavailable", http.StatusServiceUnavailable)
	}
	switch name {
	case "sandbox_exec":
		return e.execSandboxExecTool(ctx, args, rawArgs, tctx)
	case "sandbox_list_files":
		return e.sandbox.ListFiles(tctx.ChannelID, strArg(args, "dir"))
	case "sandbox_read_file":
		content, size, truncated, err := e.sandbox.ReadTextFile(tctx.ChannelID, strArg(args, "path"), intArg(args, "max_bytes", 65536))
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": strArg(args, "path"), "size_bytes": size, "truncated": truncated, "content": content}, nil
	case "sandbox_view_media":
		return e.execSandboxViewMediaTool(ctx, args, tctx)
	case "sandbox_write_file":
		rel, err := e.sandbox.WriteTextFile(tctx.ChannelID, strArg(args, "path"), strArg(args, "content"))
		if err != nil {
			return nil, err
		}
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, rel, tctx.TopicID, "sandbox", "", "")
		return map[string]any{"path": rel, "status": "written"}, nil
	case "sandbox_publish_file":
		relPath := strArg(args, "path")
		f, w, err := e.PublishSandboxFile(tctx.ChannelID, relPath, strArg(args, "title"))
		if err != nil {
			return nil, err
		}
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, relPath, tctx.TopicID, "published", f.ID, strArg(args, "title"))
		if tctx.Widgets != nil && (tctx.Published == nil || tctx.Published.markPublished(relPath)) {
			*tctx.Widgets = append(*tctx.Widgets, w)
		}
		return map[string]any{"published": true, "file": f}, nil
	case "sandbox_vault_bridge":
		return e.execSandboxVaultBridgeTool(ctx, args, tctx)
	case "sandbox_install_packages":
		return e.execSandboxInstallPackagesTool(ctx, args, rawArgs, tctx)
	case "sandbox_reset":
		clearOutput := boolArg(args, "clear_output")
		if err := e.ResetSandbox(ctx, tctx.ChannelID, clearOutput); err != nil {
			return nil, err
		}
		return map[string]any{"reset": true, "clear_output": clearOutput}, nil
	default:
		return nil, newErr("unknown sandbox tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execSandboxExecTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	req := SandboxExecRequest{
		Script:       strArg(args, "script"),
		Command:      strArg(args, "command"),
		Lang:         strArg(args, "lang"),
		Workdir:      strArg(args, "workdir"),
		TimeoutSec:   intArg(args, "timeout_sec", 30),
		Internet:     boolArg(args, "internet"),
		AllowedHosts: strSliceArg(args, "allowed_hosts"),
		Reason:       strArg(args, "reason"),
	}
	if req.Script == "" && req.Command == "" {
		return nil, newErr("either script or command is required", http.StatusBadRequest)
	}
	if !tctx.BypassHITL {
		if req.Internet {
			hosts := "public internet (ports 80/443)"
			if len(req.AllowedHosts) > 0 {
				hosts = strings.Join(req.AllowedHosts, ", ")
			}
			summary := fmt.Sprintf("Run sandbox command with internet access (%s)", hosts)
			if req.Reason != "" {
				summary += ": " + truncateText(req.Reason, 100)
			}
			return nil, &approvalRequiredError{
				ToolName:  "sandbox_exec",
				Summary:   summary,
				RiskLevel: "sandbox_internet",
				ArgsJSON:  cmp.Or(rawArgs, "{}"),
			}
		}
		if tctx.Source != "chat" && tctx.Source != "approval" {
			return nil, &approvalRequiredError{
				ToolName:  "sandbox_exec",
				Summary:   fmt.Sprintf("Run sandbox command during %s run", cmp.Or(tctx.Source, "background")),
				RiskLevel: "sandbox_exec",
				ArgsJSON:  cmp.Or(rawArgs, "{}"),
			}
		}
	}
	started := time.Now()
	res, err := e.sandbox.Exec(ctx, tctx.Config.Sandbox, tctx.ChannelID, req)
	if err != nil {
		return nil, err
	}
	durMs := time.Since(started).Milliseconds()
	for _, rel := range res.NewFiles {
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, rel, tctx.TopicID, "sandbox", "", "")
	}
	e.recordSandboxRunWidget(tctx, req, res, durMs)
	autoPublished := e.autoPublishSandboxImages(tctx, res.NewFiles)
	return map[string]any{
		"exit_code":            res.ExitCode,
		"stdout":               res.Stdout,
		"stderr":               res.Stderr,
		"truncated":            res.Truncated,
		"new_files":            res.NewFiles,
		"contacted_hosts":      res.ContactedHosts,
		"auto_published_files": autoPublished,
	}, nil
}

func (e *Engine) recordSandboxRunWidget(tctx *toolExecContext, req SandboxExecRequest, res SandboxExecResult, durMs int64) {
	if tctx == nil || tctx.Widgets == nil {
		return
	}
	effLang := strings.ToLower(cmp.Or(strings.TrimSpace(req.Lang), "python"))
	if strings.TrimSpace(req.Script) == "" && strings.TrimSpace(req.Command) != "" {
		effLang = "sh"
	}
	*tctx.Widgets = append(*tctx.Widgets, WidgetPayload{
		Kind:  "sandbox_run",
		Title: fmt.Sprintf("%s · %dms", effLang, durMs),
		Data: map[string]any{
			"lang":            effLang,
			"code":            truncateText(cmp.Or(strings.TrimSpace(req.Script), strings.TrimSpace(req.Command)), 4000),
			"exit_code":       res.ExitCode,
			"duration_ms":     durMs,
			"stdout":          truncateText(res.Stdout, 4000),
			"stderr":          truncateText(res.Stderr, 4000),
			"truncated":       res.Truncated,
			"new_files":       res.NewFiles,
			"contacted_hosts": res.ContactedHosts,
			"internet":        req.Internet,
		},
	})
}

func (e *Engine) autoPublishSandboxImages(tctx *toolExecContext, newFiles []string) []string {
	if tctx == nil || tctx.Widgets == nil || len(newFiles) == 0 {
		return nil
	}
	var published []string
	var entries []any
	for _, rel := range newFiles {
		if len(published) >= maxVisionImagesPerMessage {
			break
		}
		absPath, cleanRel, err := e.sandbox.ResolveWorkPath(tctx.ChannelID, rel)
		if err != nil {
			continue
		}
		mimeType := detectFileMIME(cleanRel, "", readHeadSample(absPath, 512))
		if !isSafeInlineImageMIME(mimeType) {
			continue
		}
		if tctx.Published != nil && !tctx.Published.markPublished(cleanRel) {
			continue
		}
		f, w, pubErr := e.PublishSandboxFile(tctx.ChannelID, cleanRel, "")
		if pubErr != nil {
			continue
		}
		published = append(published, cleanRel)
		if dm, ok := w.Data.(map[string]any); ok {
			if rawList, ok := dm["files"].([]any); ok {
				entries = append(entries, rawList...)
				continue
			}
		}
		entries = append(entries, fileWidgetEntry(f))
	}
	if len(entries) > 0 {
		*tctx.Widgets = append(*tctx.Widgets, WidgetPayload{
			Kind:  "files",
			Title: "Generated Images",
			Data:  map[string]any{"files": entries},
		})
	}
	return published
}

func isVideoMIME(m string) bool {
	base := normalizeMIMEType(m)
	return strings.HasPrefix(base, "video/")
}

func (e *Engine) execSandboxViewMediaTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	relPath := strArg(args, "path")
	if relPath == "" {
		return nil, newErr("path is required", http.StatusBadRequest)
	}
	absPath, cleanRel, err := e.sandbox.ResolveWorkPath(tctx.ChannelID, relPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newErr(fmt.Sprintf("sandbox file %q not found", relPath), http.StatusNotFound)
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, newErr(fmt.Sprintf("%q is a directory", relPath), http.StatusBadRequest)
	}
	mimeType := detectFileMIME(cleanRel, "", readHeadSample(absPath, 512))
	if isSafeInlineImageMIME(mimeType) {
		return e.attachSandboxImageForVision(cleanRel, absPath, mimeType, tctx)
	}
	if normalizeMIMEType(mimeType) == "application/pdf" {
		return e.viewSandboxPDFPages(ctx, cleanRel, args, tctx)
	}
	if isVideoMIME(mimeType) {
		return e.viewSandboxVideoFrames(ctx, cleanRel, mimeType, args, tctx)
	}
	return nil, newErr(fmt.Sprintf("sandbox_view_media supports images, PDFs, and videos (got %s)", mimeType), http.StatusBadRequest)
}

func (e *Engine) attachSandboxImageForVision(cleanRel, absPath, mimeType string, tctx *toolExecContext) (any, error) {
	dataURI, outMIME, sizeBytes, err := encodeImageFileDataURI(absPath, mimeType, e.maxSandboxFileBytes())
	if err != nil {
		return nil, err
	}
	if tctx.PendingMedia != nil {
		appendVisionMediaParts(tctx.PendingMedia, []ContentPart{
			{Type: "text", Text: fmt.Sprintf("[Sandbox image /work/%s (%s, %s)]", cleanRel, formatByteSize(sizeBytes), outMIME)},
			{Type: "image_url", ImageURL: &ImageURLPart{URL: dataURI, Detail: "auto"}},
		})
	}
	return map[string]any{
		"path":            cleanRel,
		"mime_type":       outMIME,
		"size_bytes":      sizeBytes,
		"images_attached": 1,
	}, nil
}

func (e *Engine) viewSandboxPDFPages(ctx context.Context, cleanRel string, args map[string]any, tctx *toolExecContext) (any, error) {
	pages, err := parsePageRanges(strArg(args, "pages"), maxVisionPDFPages)
	if err != nil {
		return nil, err
	}
	dpi := min(max(intArg(args, "dpi", 150), 72), 220)
	tag := randomScriptTag()
	workDir, err := e.sandbox.WorkDir(tctx.ChannelID)
	if err != nil {
		return nil, err
	}
	defer cleanupSandboxViewArtifacts(workDir, tag)

	payloadJSON, _ := json.Marshal(map[string]any{
		"pdf":    "/work/" + cleanRel,
		"pages":  pages,
		"dpi":    dpi,
		"prefix": "/work/.fleet_view_" + tag,
	})
	script := fmt.Sprintf(`import json, subprocess, sys
cfg = json.loads(%q)
for p in cfg["pages"]:
    out_prefix = f"{cfg['prefix']}_p{p}"
    proc = subprocess.run(
        ["pdftoppm", "-png", "-singlefile", "-r", str(cfg["dpi"]), "-f", str(p), "-l", str(p), cfg["pdf"], out_prefix],
        capture_output=True, text=True,
    )
    if proc.returncode != 0:
        sys.stderr.write(f"page {p}: {proc.stderr.strip()}\n")
`, string(payloadJSON))

	res, err := e.sandbox.Exec(ctx, tctx.Config.Sandbox, tctx.ChannelID, SandboxExecRequest{
		Script:     script,
		Lang:       "python",
		TimeoutSec: 60,
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 && strings.TrimSpace(res.Stderr) != "" {
		return nil, newErr("failed to render PDF pages: "+strings.TrimSpace(res.Stderr), http.StatusBadRequest)
	}

	renderedIdx, attached := e.attachRenderedViewPNGs(
		workDir,
		func(i int) string { return fmt.Sprintf(".fleet_view_%s_p%d.png", tag, pages[i]) },
		func(i int) string { return fmt.Sprintf("[Sandbox PDF /work/%s page %d]", cleanRel, pages[i]) },
		len(pages),
		tctx.PendingMedia,
	)
	rendered := make([]int, 0, len(renderedIdx))
	for _, i := range renderedIdx {
		rendered = append(rendered, pages[i])
	}
	if len(rendered) == 0 {
		return nil, newErr(cmp.Or(strings.TrimSpace(res.Stderr), "no PDF pages rendered (check page range or pdftoppm availability)"), http.StatusBadRequest)
	}
	return map[string]any{
		"path":            cleanRel,
		"mime_type":       "application/pdf",
		"pages_rendered":  rendered,
		"dpi":             dpi,
		"images_attached": attached,
	}, nil
}

func (e *Engine) attachRenderedViewPNGs(
	workDir string,
	filenameAt func(int) string,
	captionAt func(int) string,
	count int,
	pendingMedia *[]ContentPart,
) ([]int, int) {
	var matched []int
	attached := 0
	maxBytes := e.maxSandboxFileBytes()
	resolvedWork := workDir
	if r, err := filepath.EvalSymlinks(workDir); err == nil {
		resolvedWork = r
	}
	root, err := os.OpenRoot(resolvedWork)
	if err != nil {
		return nil, 0
	}
	defer func() { _ = root.Close() }()
	for i := range count {
		relName := filepath.Clean(strings.TrimSpace(filenameAt(i)))
		if relName == "" || relName == "." || filepath.IsAbs(relName) || strings.HasPrefix(relName, "..") {
			continue
		}
		f, oErr := root.Open(relName)
		if oErr != nil {
			continue
		}
		dataURI, _, _, encErr := encodeImageFromReader(f, relName, "image/png", maxBytes)
		_ = f.Close()
		if encErr != nil {
			continue
		}
		matched = append(matched, i)
		if pendingMedia != nil {
			appendVisionMediaParts(pendingMedia, []ContentPart{
				{Type: "text", Text: captionAt(i)},
				{Type: "image_url", ImageURL: &ImageURLPart{URL: dataURI, Detail: "auto"}},
			})
			attached++
		}
	}
	return matched, attached
}

func (e *Engine) viewSandboxVideoFrames(ctx context.Context, cleanRel, mimeType string, args map[string]any, tctx *toolExecContext) (any, error) {
	if !slices.Contains(tctx.Config.Sandbox.Profiles, "media") {
		return nil, newErr("video frame extraction requires the \"media\" sandbox profile (ffmpeg)", http.StatusFailedDependency)
	}
	timestamps, err := validateVideoTimestamps(strSliceArg(args, "timestamps"), maxVisionVideoFrames)
	if err != nil {
		return nil, err
	}
	tag := randomScriptTag()
	workDir, err := e.sandbox.WorkDir(tctx.ChannelID)
	if err != nil {
		return nil, err
	}
	defer cleanupSandboxViewArtifacts(workDir, tag)

	payloadJSON, _ := json.Marshal(map[string]any{
		"video":      "/work/" + cleanRel,
		"timestamps": timestamps,
		"prefix":     "/work/.fleet_view_" + tag,
	})
	script := fmt.Sprintf(`import json, subprocess, sys
cfg = json.loads(%q)
for idx, ts in enumerate(cfg["timestamps"]):
    out_png = f"{cfg['prefix']}_f{idx}.png"
    proc = subprocess.run(
        ["ffmpeg", "-y", "-ss", ts, "-i", cfg["video"], "-frames:v", "1", "-q:v", "2", out_png],
        capture_output=True, text=True,
    )
    if proc.returncode != 0:
        sys.stderr.write(f"{ts}: {proc.stderr.strip()}\n")
`, string(payloadJSON))

	res, err := e.sandbox.Exec(ctx, tctx.Config.Sandbox, tctx.ChannelID, SandboxExecRequest{
		Script:     script,
		Lang:       "python",
		TimeoutSec: 60,
	})
	if err != nil {
		return nil, err
	}
	matchedIdx, attached := e.attachRenderedViewPNGs(
		workDir,
		func(i int) string { return fmt.Sprintf(".fleet_view_%s_f%d.png", tag, i) },
		func(i int) string { return fmt.Sprintf("[Sandbox video /work/%s frame @ %s]", cleanRel, timestamps[i]) },
		len(timestamps),
		tctx.PendingMedia,
	)
	extracted := make([]string, 0, len(matchedIdx))
	for _, i := range matchedIdx {
		extracted = append(extracted, timestamps[i])
	}
	if len(extracted) == 0 {
		return nil, newErr(cmp.Or(strings.TrimSpace(res.Stderr), "no video frames extracted"), http.StatusBadRequest)
	}
	return map[string]any{
		"path":            cleanRel,
		"mime_type":       mimeType,
		"timestamps":      extracted,
		"images_attached": attached,
	}, nil
}

func cleanupSandboxViewArtifacts(workDir, tag string) {
	matches, err := filepath.Glob(filepath.Join(workDir, ".fleet_view_"+tag+"_*"))
	if err != nil {
		return
	}
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

func (e *Engine) execSandboxVaultBridgeTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(strArg(args, "action"))
	vaultName := strArg(args, "vault")
	vaultPath := strArg(args, "vault_path")
	sandboxPath := strArg(args, "sandbox_path")
	if vaultPath == "" {
		return nil, newErr("vault_path is required", http.StatusBadRequest)
	}
	switch action {
	case "import":
		v, mount, err := e.ResolveVault(vaultName)
		if err != nil {
			return nil, err
		}
		data, err := v.ReadFileBytes(vaultPath, e.maxSandboxFileBytes())
		if err != nil {
			return nil, err
		}
		if sandboxPath == "" {
			sandboxPath = "in/" + SanitizeFileName(filepath.Base(vaultPath))
		}
		cleanRel, err := cleanWorkRelPath(sandboxPath)
		if err != nil {
			return nil, err
		}
		if cleanRel == "." {
			return nil, newErr("sandbox_path is required", http.StatusBadRequest)
		}
		root, err := e.sandbox.openWorkRoot(tctx.ChannelID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		if err := writeFileInRoot(root, cleanRel, data, 0o644); err != nil {
			return nil, err
		}
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, filepath.ToSlash(cleanRel), tctx.TopicID, "vault", "", mount.Name+":"+vaultPath)
		return map[string]any{
			"status":       "imported",
			"vault":        mount.Name,
			"vault_path":   vaultPath,
			"sandbox_path": filepath.ToSlash(cleanRel),
			"size_bytes":   len(data),
		}, nil
	case "export":
		if sandboxPath == "" {
			return nil, newErr("sandbox_path is required for export", http.StatusBadRequest)
		}
		content, _, truncated, err := e.sandbox.ReadTextFile(tctx.ChannelID, sandboxPath, 256*1024)
		if err != nil {
			return nil, err
		}
		if truncated {
			return nil, newErr("sandbox file exceeds 256 KB text export limit; use sandbox_publish_file for binary/large files", http.StatusRequestEntityTooLarge)
		}
		writeArgs := map[string]any{
			"vault":   vaultName,
			"path":    vaultPath,
			"content": content,
		}
		rawWrite, _ := json.Marshal(writeArgs)
		return e.execVaultWriteTool(ctx, "vault_write", writeArgs, string(rawWrite), tctx)
	default:
		return nil, newErr("action must be \"import\" or \"export\"", http.StatusBadRequest)
	}
}

func (e *Engine) execSandboxInstallPackagesTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("sandbox_install_packages is only allowed during direct user chat", http.StatusForbidden)
	}
	aptPkgs := normalizeStringList(strSliceArg(args, "apt_packages"))
	pipPkgs := normalizeStringList(strSliceArg(args, "pip_packages"))
	if len(aptPkgs) == 0 && len(pipPkgs) == 0 {
		return nil, newErr("at least one apt_packages or pip_packages entry is required", http.StatusBadRequest)
	}
	for _, pkg := range aptPkgs {
		if err := ValidateAptPackageName(pkg); err != nil {
			return nil, err
		}
	}
	for _, spec := range pipPkgs {
		if err := ValidatePipPackageSpec(spec); err != nil {
			return nil, err
		}
	}
	if !tctx.BypassHITL {
		var parts []string
		if len(aptPkgs) > 0 {
			parts = append(parts, "apt: "+strings.Join(aptPkgs, ", "))
		}
		if len(pipPkgs) > 0 {
			parts = append(parts, "pip: "+strings.Join(pipPkgs, ", "))
		}
		summary := "Install sandbox packages (" + strings.Join(parts, "; ") + ")"
		if reason := strArg(args, "reason"); reason != "" {
			summary += " — " + truncateText(reason, 100)
		}
		return nil, &approvalRequiredError{
			ToolName:  "sandbox_install_packages",
			Summary:   summary,
			RiskLevel: "sandbox_packages",
			ArgsJSON:  cmp.Or(rawArgs, "{}"),
		}
	}

	e.configWriteMu.Lock()
	cur := e.Config()
	cur.Sandbox.ExtraAptPackages = normalizeStringList(append(cur.Sandbox.ExtraAptPackages, aptPkgs...))
	cur.Sandbox.ExtraPipPackages = normalizeStringList(append(cur.Sandbox.ExtraPipPackages, pipPkgs...))
	view, err := e.updateConfigLocked(cur, false)
	e.configWriteMu.Unlock()
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := e.sandbox.BuildImages(buildCtx, tctx.Config.Sandbox, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":             "installed",
		"image":              res.Image,
		"extra_apt_packages": view.Sandbox.ExtraAptPackages,
		"extra_pip_packages": view.Sandbox.ExtraPipPackages,
	}, nil
}
