package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	customToolsRootDir       = "_tools"
	customToolManifestFile   = "tool.json"
	maxCustomToolFiles       = 16
	maxCustomToolFileBytes   = 256 * 1024
	maxCustomToolBundleBytes = 512 * 1024
	maxCustomToolDepth       = 3

	customToolStatusApproved   = "approved"
	customToolStatusUnapproved = "unapproved"
	customToolStatusModified   = "modified"
	customToolStatusInvalid    = "invalid"
)

var customToolNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// CustomToolManifest describes a runtime custom tool stored under _tools/<name>/tool.json.
type CustomToolManifest struct {
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	Lang            string         `json:"lang"`
	Parameters      map[string]any `json:"parameters,omitempty"`
	Internet        bool           `json:"internet,omitempty"`
	RequireApproval bool           `json:"require_approval,omitempty"`
	AllowBackground bool           `json:"allow_background,omitempty"`
	TimeoutSec      int            `json:"timeout_sec,omitempty"`
}

// CustomToolBundle holds the validated manifest, entrypoint code, exact file bytes, and SHA-256 digest.
type CustomToolBundle struct {
	Manifest       CustomToolManifest
	EntrypointRel  string
	EntrypointCode string
	Files          map[string][]byte
	SHA256         string
}

// CustomToolSummary is a secret-free metadata view of one _tools/<name>/ entry and its trust state.
type CustomToolSummary struct {
	Name            string   `json:"name"`
	CallPath        string   `json:"call_path,omitempty"`
	Description     string   `json:"description,omitempty"`
	Lang            string   `json:"lang,omitempty"`
	Status          string   `json:"status"`
	SHA256          string   `json:"sha256,omitempty"`
	Internet        bool     `json:"internet,omitempty"`
	RequireApproval bool     `json:"require_approval,omitempty"`
	AllowBackground bool     `json:"allow_background,omitempty"`
	TimeoutSec      int      `json:"timeout_sec,omitempty"`
	Files           []string `json:"files,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// ComputeCustomToolHash computes a deterministic SHA-256 hex digest over all files in a custom tool bundle.
func ComputeCustomToolHash(files map[string][]byte) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, filepath.ToSlash(k))
	}
	sort.Strings(keys)

	h := sha256.New()
	_, _ = h.Write([]byte("v1\n"))
	for _, k := range keys {
		data := files[k]
		_, _ = fmt.Fprintf(h, "%s\x00%d\n", k, len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validateCustomToolName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if !customToolNameRE.MatchString(name) {
		return "", newErr("custom tool name must match ^[a-z][a-z0-9_]{0,47}$", http.StatusBadRequest)
	}
	return name, nil
}

func customToolEntrypoint(lang string) (string, string, error) {
	norm, err := validateCodeExecLang(lang)
	if err != nil {
		return "", "", err
	}
	if norm == "ts" {
		return "ts", "run.ts", nil
	}
	return "python", "run.py", nil
}

func normalizeCustomToolManifest(m CustomToolManifest) (CustomToolManifest, string, error) {
	name, err := validateCustomToolName(m.Name)
	if err != nil {
		return CustomToolManifest{}, "", err
	}
	desc := strings.TrimSpace(m.Description)
	if desc == "" {
		return CustomToolManifest{}, "", newErr("custom tool description is required", http.StatusBadRequest)
	}
	if len(desc) > 1024 {
		return CustomToolManifest{}, "", newErr("custom tool description exceeds 1024 characters", http.StatusBadRequest)
	}
	lang, entryRel, err := customToolEntrypoint(m.Lang)
	if err != nil {
		return CustomToolManifest{}, "", err
	}
	params := m.Parameters
	if len(params) == 0 {
		params = schemaObj(map[string]any{})
	} else {
		if _, hasType := params["type"]; !hasType {
			params = mapsCloneShallow(params)
			params["type"] = "object"
		}
		if _, hasProps := params["properties"]; !hasProps {
			params = mapsCloneShallow(params)
			params["properties"] = map[string]any{}
		}
	}
	timeoutSec := m.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultCodeExecTimeout
	}
	timeoutSec = min(timeoutSec, DefaultSandboxMaxTimeoutSec)

	norm := CustomToolManifest{
		Name:            name,
		Description:     desc,
		Lang:            lang,
		Parameters:      params,
		Internet:        m.Internet,
		RequireApproval: m.RequireApproval,
		AllowBackground: m.AllowBackground,
		TimeoutSec:      timeoutSec,
	}
	return norm, entryRel, nil
}

func mapsCloneShallow(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	maps.Copy(out, src)
	return out
}

func validateCustomToolSubpath(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", newErr("invalid custom tool file path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("custom tool file path must be relative", http.StatusBadRequest)
	}
	slash := filepath.ToSlash(filepath.Clean(trimmed))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || strings.Contains(slash, "/../") {
		return "", newErr("custom tool file path escapes tool directory", http.StatusBadRequest)
	}
	if slash == customToolManifestFile || slash == "run.py" || slash == "run.ts" {
		return "", newErr(fmt.Sprintf("%s cannot be supplied as a companion file", slash), http.StatusBadRequest)
	}
	for seg := range strings.SplitSeq(slash, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", newErr("hidden files are not allowed in custom tool bundles", http.StatusBadRequest)
		}
	}
	return slash, nil
}

func buildCustomToolBundleMap(manifest CustomToolManifest, code string, extraFiles map[string][]byte) (CustomToolManifest, map[string][]byte, error) {
	norm, entryRel, err := normalizeCustomToolManifest(manifest)
	if err != nil {
		return CustomToolManifest{}, nil, err
	}
	if strings.TrimSpace(code) == "" {
		return CustomToolManifest{}, nil, newErr("custom tool code is required", http.StatusBadRequest)
	}
	codeBytes := []byte(code)
	if len(codeBytes) > maxCustomToolFileBytes {
		return CustomToolManifest{}, nil, newErr(fmt.Sprintf("%s exceeds %d byte limit", entryRel, maxCustomToolFileBytes), http.StatusBadRequest)
	}
	manifestBytes, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return CustomToolManifest{}, nil, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if len(extraFiles)+2 > maxCustomToolFiles {
		return CustomToolManifest{}, nil, newErr(fmt.Sprintf("custom tool bundle exceeds %d file limit", maxCustomToolFiles), http.StatusBadRequest)
	}

	files := map[string][]byte{
		customToolManifestFile: manifestBytes,
		entryRel:               codeBytes,
	}
	totalBytes := len(manifestBytes) + len(codeBytes)
	for rawSub, data := range extraFiles {
		sub, sErr := validateCustomToolSubpath(rawSub)
		if sErr != nil {
			return CustomToolManifest{}, nil, sErr
		}
		if len(data) > maxCustomToolFileBytes {
			return CustomToolManifest{}, nil, newErr(fmt.Sprintf("custom tool file %q exceeds %d byte limit", sub, maxCustomToolFileBytes), http.StatusBadRequest)
		}
		totalBytes += len(data)
		if totalBytes > maxCustomToolBundleBytes {
			return CustomToolManifest{}, nil, newErr(fmt.Sprintf("custom tool bundle exceeds %d byte total limit", maxCustomToolBundleBytes), http.StatusBadRequest)
		}
		files[sub] = append([]byte(nil), data...)
	}
	return norm, files, nil
}

// ListCustomToolDirs lists sorted custom tool directory names under _tools/.
func (v *Vault) ListCustomToolDirs() ([]string, error) {
	_, rootFull, err := v.ResolveRel(customToolsRootDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(rootFull)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, ent := range entries {
		if ent == nil || !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		names = append(names, ent.Name())
	}
	sort.Strings(names)
	return names, nil
}

// LoadCustomToolBundle reads and validates _tools/<name>/ into memory with its SHA-256 digest.
func (v *Vault) LoadCustomToolBundle(name string) (*CustomToolBundle, error) {
	cleanName, err := validateCustomToolName(name)
	if err != nil {
		return nil, err
	}
	_, dirFull, err := v.ResolveRel(customToolsRootDir + "/" + cleanName)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(dirFull)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, newErr(fmt.Sprintf("custom tool %q not found", cleanName), http.StatusNotFound)
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, newErr(fmt.Sprintf("custom tool %q must be a real directory", cleanName), http.StatusBadRequest)
	}

	files, err := readCustomToolDirFiles(dirFull)
	if err != nil {
		return nil, err
	}
	rawManifest, ok := files[customToolManifestFile]
	if !ok {
		return nil, newErr(fmt.Sprintf("custom tool %q is missing %s", cleanName, customToolManifestFile), http.StatusBadRequest)
	}
	var raw CustomToolManifest
	if err := json.Unmarshal(rawManifest, &raw); err != nil {
		return nil, newErr(fmt.Sprintf("invalid %s for %q: %v", customToolManifestFile, cleanName, err), http.StatusBadRequest)
	}
	if strings.TrimSpace(raw.Name) == "" {
		raw.Name = cleanName
	} else if strings.TrimSpace(raw.Name) != cleanName {
		return nil, newErr(fmt.Sprintf("manifest name %q does not match directory %q", raw.Name, cleanName), http.StatusBadRequest)
	}
	norm, entryRel, err := normalizeCustomToolManifest(raw)
	if err != nil {
		return nil, err
	}
	entryBytes, ok := files[entryRel]
	if !ok || strings.TrimSpace(string(entryBytes)) == "" {
		return nil, newErr(fmt.Sprintf("custom tool %q is missing entrypoint %s", cleanName, entryRel), http.StatusBadRequest)
	}
	return &CustomToolBundle{
		Manifest:       norm,
		EntrypointRel:  entryRel,
		EntrypointCode: string(entryBytes),
		Files:          files,
		SHA256:         ComputeCustomToolHash(files),
	}, nil
}

func readCustomToolDirFiles(dirFull string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	var totalBytes int
	walkErr := filepath.WalkDir(dirFull, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d == nil || p == dirFull {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return newErr("symlinks are forbidden inside _tools", http.StatusBadRequest)
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			if d.Name() == ".DS_Store" {
				return nil
			}
			return newErr(fmt.Sprintf("hidden file %q is forbidden inside _tools", d.Name()), http.StatusBadRequest)
		}
		if d.IsDir() {
			return nil
		}
		if len(files)+1 > maxCustomToolFiles {
			return newErr(fmt.Sprintf("custom tool exceeds %d file limit", maxCustomToolFiles), http.StatusBadRequest)
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		if info.Size() > maxCustomToolFileBytes {
			return newErr(fmt.Sprintf("custom tool file %q exceeds %d byte limit", d.Name(), maxCustomToolFileBytes), http.StatusBadRequest)
		}
		totalBytes += int(info.Size())
		if totalBytes > maxCustomToolBundleBytes {
			return newErr(fmt.Sprintf("custom tool bundle exceeds %d byte total limit", maxCustomToolBundleBytes), http.StatusBadRequest)
		}
		rel, rErr := filepath.Rel(dirFull, p)
		if rErr != nil {
			return rErr
		}
		data, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return files, nil
}

// SaveCustomToolBundle atomically writes _tools/<name>/ with 0644 files and returns the loaded bundle.
func (v *Vault) SaveCustomToolBundle(manifest CustomToolManifest, code string, extraFiles map[string][]byte) (*CustomToolBundle, error) {
	norm, files, err := buildCustomToolBundleMap(manifest, code, extraFiles)
	if err != nil {
		return nil, err
	}
	_, rootFull, err := v.ResolveRel(customToolsRootDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(rootFull, 0o755); err != nil {
		return nil, err
	}
	_, dirFull, err := v.ResolveRel(customToolsRootDir + "/" + norm.Name)
	if err != nil {
		return nil, err
	}

	tmpDir, err := os.MkdirTemp(rootFull, ".tmp-"+norm.Name+"-*")
	if err != nil {
		return nil, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	for rel, data := range files {
		dest := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dest), 0o755); mkErr != nil {
			return nil, mkErr
		}
		if wErr := os.WriteFile(dest, data, 0o644); wErr != nil {
			return nil, wErr
		}
	}
	if err := swapTempDirIntoTarget(tmpDir, dirFull); err != nil {
		return nil, err
	}
	cleanupTmp = false
	return v.LoadCustomToolBundle(norm.Name)
}

func swapTempDirIntoTarget(tmpDir, targetDir string) error {
	backupDir := ""
	if _, statErr := os.Lstat(targetDir); statErr == nil {
		backupDir = targetDir + ".bak-" + randomScriptTag()
		if err := os.Rename(targetDir, backupDir); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpDir, targetDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, targetDir)
		}
		return err
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

// RemoveCustomTool deletes _tools/<name>/ inside the vault jail.
func (v *Vault) RemoveCustomTool(name string) error {
	cleanName, err := validateCustomToolName(name)
	if err != nil {
		return err
	}
	_, dirFull, err := v.ResolveRel(customToolsRootDir + "/" + cleanName)
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(dirFull); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return newErr(fmt.Sprintf("custom tool %q not found", cleanName), http.StatusNotFound)
		}
		return statErr
	}
	return os.RemoveAll(dirFull)
}

func customToolTrustMatches(bundle *CustomToolBundle, trust CustomToolTrust) bool {
	if bundle == nil || trust.ContentSHA256 == "" {
		return false
	}
	return bundle.SHA256 == trust.ContentSHA256 &&
		bundle.Manifest.Internet == trust.Internet &&
		bundle.Manifest.RequireApproval == trust.RequireApproval &&
		bundle.Manifest.AllowBackground == trust.AllowBackground
}

func customToolBundleSummary(bundle *CustomToolBundle, status string) CustomToolSummary {
	fileList := make([]string, 0, len(bundle.Files))
	for k := range bundle.Files {
		fileList = append(fileList, k)
	}
	sort.Strings(fileList)
	return CustomToolSummary{
		Name:            bundle.Manifest.Name,
		CallPath:        "custom." + bundle.Manifest.Name,
		Description:     bundle.Manifest.Description,
		Lang:            bundle.Manifest.Lang,
		Status:          status,
		SHA256:          bundle.SHA256,
		Internet:        bundle.Manifest.Internet,
		RequireApproval: bundle.Manifest.RequireApproval,
		AllowBackground: bundle.Manifest.AllowBackground,
		TimeoutSec:      bundle.Manifest.TimeoutSec,
		Files:           fileList,
	}
}

func (e *Engine) listCustomToolSummaries() ([]CustomToolSummary, map[string]*CustomToolBundle) {
	v, err := e.vault()
	if err != nil || v == nil {
		return nil, nil
	}
	dirs, err := v.ListCustomToolDirs()
	if err != nil || len(dirs) == 0 {
		return nil, nil
	}
	var trusts map[string]CustomToolTrust
	if e.store != nil {
		trusts, _ = e.store.ListCustomToolTrusts()
	}
	summaries := make([]CustomToolSummary, 0, len(dirs))
	approved := make(map[string]*CustomToolBundle)
	for _, name := range dirs {
		bundle, bErr := v.LoadCustomToolBundle(name)
		if bErr != nil {
			summaries = append(summaries, CustomToolSummary{
				Name:   name,
				Status: customToolStatusInvalid,
				Error:  bErr.Error(),
			})
			continue
		}
		trust, hasTrust := trusts[bundle.Manifest.Name]
		status := customToolStatusUnapproved
		if hasTrust {
			if customToolTrustMatches(bundle, trust) {
				status = customToolStatusApproved
				approved[bundle.Manifest.Name] = bundle
			} else {
				status = customToolStatusModified
			}
		}
		summaries = append(summaries, customToolBundleSummary(bundle, status))
	}
	return summaries, approved
}

func (e *Engine) approvedCustomToolSpecs() []ToolSpec {
	_, approved := e.listCustomToolSummaries()
	if len(approved) == 0 {
		return nil
	}
	names := make([]string, 0, len(approved))
	for name := range approved {
		names = append(names, name)
	}
	sort.Strings(names)
	specs := make([]ToolSpec, 0, len(names))
	for _, name := range names {
		b := approved[name]
		specs = append(specs, makeToolSpec("custom__"+b.Manifest.Name, b.Manifest.Description, b.Manifest.Parameters))
	}
	return specs
}

func customAdminToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("custom_tool_list", "List runtime custom tools in _tools/ with their trust status (approved, unapproved, modified, invalid), SHA-256 digest, and permissions.", schemaObj(map[string]any{})),
		makeToolSpec("custom_tool_read", "Inspect a _tools/<name>/ bundle manifest, entrypoint code, companion file list (or a specific file), and SHA-256 trust status.", schemaObj(map[string]any{
			"name": strProp("Custom tool name"),
			"file": strProp("Optional relative file path inside _tools/<name>/ to read"),
		}, "name")),
		makeToolSpec("custom_tool_write", "Create or update a hot-reloadable runtime custom tool under _tools/<name>/ (direct user chat only; approval-gated; saves SHA-256 trust so custom.<name> is immediately usable).", schemaObj(map[string]any{
			"name":             strProp("Snake_case tool identifier matching ^[a-z][a-z0-9_]{0,47}$"),
			"description":      strProp("Concise description of what the tool does and expects"),
			"lang":             strProp("Runtime language: python (default, run.py) or ts (run.ts)"),
			"code":             strProp("Entrypoint script reading ARGS and returning RESULT/last expression; can call fleet.*, vault.*, mcp.*, creds.*, ui.*"),
			"parameters":       map[string]any{"type": "object", "description": "JSON Schema object describing expected input arguments"},
			"files":            map[string]any{"type": "object", "description": "Optional map of relative companion filenames to UTF-8 text contents"},
			"internet":         boolProp("Allow sandbox egress proxy when running this tool (default false; prompts for approval on run if true)"),
			"require_approval": boolProp("Require HITL approval each time this tool runs (default false)"),
			"allow_background": boolProp("Allow background heartbeat/timer/event turns to run this tool without approval (default false)"),
			"timeout_sec":      intProp("Execution timeout in seconds (default 60, max 300)"),
		}, "name", "description", "code")),
		makeToolSpec("custom_tool_approve", "Inspect and approve an unapproved or externally modified _tools/<name>/ bundle by recording its current SHA-256 digest (direct user chat only; approval-gated).", schemaObj(map[string]any{
			"name": strProp("Custom tool name to trust"),
		}, "name")),
		makeToolSpec("custom_tool_remove", "Delete a _tools/<name>/ custom tool bundle and revoke its trust record (direct user chat only; approval-gated).", schemaObj(map[string]any{
			"name": strProp("Custom tool name to delete"),
		}, "name")),
	}
}

func (e *Engine) dispatchCustomToolAdmin(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "custom_tool_list":
		summaries, _ := e.listCustomToolSummaries()
		return map[string]any{"tools": summaries, "count": len(summaries)}, nil
	case "custom_tool_read":
		return e.execCustomToolRead(args)
	case "custom_tool_write":
		return e.execCustomToolWrite(ctx, args, rawArgs, tctx)
	case "custom_tool_approve":
		return e.execCustomToolApprove(ctx, args, rawArgs, tctx)
	case "custom_tool_remove":
		return e.execCustomToolRemove(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown custom admin tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execCustomToolRead(args map[string]any) (any, error) {
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	status := customToolStatusUnapproved
	if e.store != nil {
		if trust, ok, _ := e.store.GetCustomToolTrust(bundle.Manifest.Name); ok {
			if customToolTrustMatches(bundle, trust) {
				status = customToolStatusApproved
			} else {
				status = customToolStatusModified
			}
		}
	}
	if fileRel := strings.TrimSpace(strArg(args, "file")); fileRel != "" {
		clean := filepath.ToSlash(filepath.Clean(fileRel))
		data, ok := bundle.Files[clean]
		if !ok {
			return nil, newErr(fmt.Sprintf("file %q not found in custom tool %q", fileRel, bundle.Manifest.Name), http.StatusNotFound)
		}
		return map[string]any{
			"name":    bundle.Manifest.Name,
			"file":    clean,
			"content": string(data),
			"status":  status,
			"sha256":  bundle.SHA256,
		}, nil
	}
	summary := customToolBundleSummary(bundle, status)
	return map[string]any{
		"summary":    summary,
		"manifest":   bundle.Manifest,
		"entrypoint": bundle.EntrypointRel,
		"code":       bundle.EntrypointCode,
	}, nil
}

func parseCustomToolWriteInput(args map[string]any) (CustomToolManifest, string, map[string][]byte, error) {
	var params map[string]any
	if rawParams, ok := args["parameters"].(map[string]any); ok {
		params = rawParams
	}
	extraFiles := make(map[string][]byte)
	if rawFiles, ok := args["files"].(map[string]any); ok {
		for k, val := range rawFiles {
			s, isStr := val.(string)
			if !isStr {
				return CustomToolManifest{}, "", nil, newErr(fmt.Sprintf("companion file %q must be a UTF-8 string", k), http.StatusBadRequest)
			}
			extraFiles[k] = []byte(s)
		}
	}
	manifest := CustomToolManifest{
		Name:            strArg(args, "name"),
		Description:     strArg(args, "description"),
		Lang:            cmp.Or(strArg(args, "lang"), "python"),
		Parameters:      params,
		Internet:        boolArg(args, "internet"),
		RequireApproval: boolArg(args, "require_approval"),
		AllowBackground: boolArg(args, "allow_background"),
		TimeoutSec:      intArg(args, "timeout_sec", defaultCodeExecTimeout),
	}
	return manifest, strArg(args, "code"), extraFiles, nil
}

func markToolsDirty(tctx *toolExecContext) {
	if tctx != nil && tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
}

func (e *Engine) execCustomToolWrite(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_write is only allowed during direct user chat", http.StatusForbidden)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	manifest, code, extraFiles, err := parseCustomToolWriteInput(args)
	if err != nil {
		return nil, err
	}
	norm, files, err := buildCustomToolBundleMap(manifest, code, extraFiles)
	if err != nil {
		return nil, err
	}
	previewHash := ComputeCustomToolHash(files)
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_write", fmt.Sprintf("Save & trust custom %s tool %q (sha256=%s, internet=%v, allow_background=%v)", norm.Lang, norm.Name, truncateText(previewHash, 12), norm.Internet, norm.AllowBackground), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	bundle, err := v.SaveCustomToolBundle(norm, code, extraFiles)
	if err != nil {
		return nil, err
	}
	if e.store != nil {
		if err := e.store.UpsertCustomToolTrust(CustomToolTrust{
			Name:            bundle.Manifest.Name,
			ContentSHA256:   bundle.SHA256,
			Lang:            bundle.Manifest.Lang,
			Internet:        bundle.Manifest.Internet,
			RequireApproval: bundle.Manifest.RequireApproval,
			AllowBackground: bundle.Manifest.AllowBackground,
			ApprovedBy:      cmp.Or(tctx.Source, "chat"),
		}); err != nil {
			return nil, err
		}
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update custom tool "+bundle.Manifest.Name)
	markToolsDirty(tctx)
	return customToolBundleSummary(bundle, customToolStatusApproved), nil
}

func (e *Engine) execCustomToolApprove(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_approve is only allowed during direct user chat", http.StatusForbidden)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if isApprovedReplay(tctx) {
		if err := verifyApprovedCustomToolBundleHash(bundle.SHA256, cmp.Or(tctx.ApprovalArgsJSON, rawArgs), bundle.Manifest.Name); err != nil {
			return nil, err
		}
	}
	pinnedArgs := buildPinnedCustomToolApproveArgs(args, rawArgs, bundle)
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_approve", fmt.Sprintf("Approve custom %s tool %q (sha256=%s, internet=%v, allow_background=%v)", bundle.Manifest.Lang, bundle.Manifest.Name, truncateText(bundle.SHA256, 12), bundle.Manifest.Internet, bundle.Manifest.AllowBackground), pinnedArgs); err != nil {
		return nil, err
	}
	if e.store != nil {
		if err := e.store.UpsertCustomToolTrust(CustomToolTrust{
			Name:            bundle.Manifest.Name,
			ContentSHA256:   bundle.SHA256,
			Lang:            bundle.Manifest.Lang,
			Internet:        bundle.Manifest.Internet,
			RequireApproval: bundle.Manifest.RequireApproval,
			AllowBackground: bundle.Manifest.AllowBackground,
			ApprovedBy:      cmp.Or(tctx.Source, "chat"),
		}); err != nil {
			return nil, err
		}
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: approve custom tool "+bundle.Manifest.Name)
	markToolsDirty(tctx)
	return customToolBundleSummary(bundle, customToolStatusApproved), nil
}

func buildPinnedCustomToolApproveArgs(args map[string]any, rawArgs string, bundle *CustomToolBundle) string {
	enriched := make(map[string]any, len(args)+2)
	maps.Copy(enriched, args)
	enriched["name"] = bundle.Manifest.Name
	enriched["expected_sha256"] = bundle.SHA256
	if b, err := json.Marshal(enriched); err == nil {
		return string(b)
	}
	return cmp.Or(rawArgs, "{}")
}

func verifyApprovedCustomToolBundleHash(actualSHA256, rawArgs, toolName string) error {
	var parsed map[string]any
	if strings.TrimSpace(rawArgs) == "" || json.Unmarshal([]byte(rawArgs), &parsed) != nil || parsed == nil {
		return newErr(fmt.Sprintf("custom tool %q approval missing expected_sha256", toolName), http.StatusConflict)
	}
	expected := strings.ToLower(strings.TrimSpace(strArg(parsed, "expected_sha256")))
	actual := strings.ToLower(strings.TrimSpace(actualSHA256))
	if expected == "" || len(expected) != len(actual) || subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) != 1 {
		return newErr(fmt.Sprintf("custom tool %q bundle SHA-256 changed since approval prompt; re-run approval for updated hash", toolName), http.StatusConflict)
	}
	return nil
}

func (e *Engine) execCustomToolRemove(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	cleanName, err := validateCustomToolName(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_remove", fmt.Sprintf("Remove custom tool %q", cleanName), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	if err := v.RemoveCustomTool(cleanName); err != nil {
		return nil, err
	}
	if e.store != nil {
		_ = e.store.DeleteCustomToolTrust(cleanName)
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: remove custom tool "+cleanName)
	markToolsDirty(tctx)
	return map[string]any{"removed": cleanName}, nil
}

func (e *Engine) verifyApprovedCustomTool(toolName string) (*CustomToolBundle, error) {
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(toolName)
	if err != nil {
		return nil, err
	}
	if e.store == nil {
		return nil, newErr("custom tool trust store unavailable", http.StatusServiceUnavailable)
	}
	trust, ok, err := e.store.GetCustomToolTrust(bundle.Manifest.Name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newErr(fmt.Sprintf("custom tool %q is unapproved; inspect it with custom_tool_read and approve with custom_tool_approve", bundle.Manifest.Name), http.StatusForbidden)
	}
	if !customToolTrustMatches(bundle, trust) {
		return nil, newErr(fmt.Sprintf("custom tool %q changed on disk (SHA-256 or permissions mismatch); inspect it with custom_tool_read and re-approve with custom_tool_approve", bundle.Manifest.Name), http.StatusForbidden)
	}
	return bundle, nil
}

func stageCustomToolFiles(workDir, tag string, bundle *CustomToolBundle, args map[string]any) ([]string, func(), error) {
	resolvedWork := workDir
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		resolvedWork = realWork
	}
	ctDirName := ".fleet_ct_" + tag
	ctHostDir := filepath.Join(resolvedWork, ctDirName)
	if err := os.MkdirAll(ctHostDir, 0o755); err != nil {
		return nil, nil, err
	}
	cleanupFiles := func() {
		_ = os.RemoveAll(ctHostDir)
	}
	for rel, data := range bundle.Files {
		dest := filepath.Join(ctHostDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			cleanupFiles()
			return nil, nil, err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			cleanupFiles()
			return nil, nil, err
		}
	}
	argsName := ".fleet_ct_args_" + tag + ".json"
	argsHostPath := filepath.Join(resolvedWork, argsName)
	argsPayload := args
	if argsPayload == nil {
		argsPayload = map[string]any{}
	}
	argsBytes, err := json.Marshal(argsPayload)
	if err != nil {
		cleanupFiles()
		return nil, nil, err
	}
	if err := os.WriteFile(argsHostPath, argsBytes, 0o644); err != nil {
		cleanupFiles()
		return nil, nil, err
	}
	env := []string{
		"FLEET_CUSTOM_TOOL_DIR=" + ctHostDir,
		"FLEET_CUSTOM_TOOL_ARGS_PATH=" + argsHostPath,
	}
	return env, func() {
		cleanupFiles()
		_ = os.Remove(argsHostPath)
	}, nil
}

func (e *Engine) checkCustomToolExecApproval(bundle *CustomToolBundle, rawArgs string, tctx *toolExecContext) error {
	var source, chID string
	var rule string
	if tctx != nil {
		source = tctx.Source
		chID = tctx.ChannelID
		rule = effectiveHITLRule(tctx.Config.HITL, chID, "custom_tool_exec")
	}
	if rule == hitlActionDeny {
		return newErr("action custom__"+bundle.Manifest.Name+" (custom_tool_exec) is denied by HITL policy", http.StatusForbidden)
	}
	if isApprovedReplay(tctx) {
		return nil
	}
	toolName := "custom__" + bundle.Manifest.Name
	if isUntrustedEventTurn(tctx) {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q during untrusted %s run", bundle.Manifest.Name, cmp.Or(source, "event")), cmp.Or(rawArgs, "{}"))
	}
	isDirectChat := source == "chat"
	if !isDirectChat && !bundle.Manifest.AllowBackground {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q during %s run", bundle.Manifest.Name, cmp.Or(source, "background")), cmp.Or(rawArgs, "{}"))
	}
	if bundle.Manifest.RequireApproval || bundle.Manifest.Internet {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q (internet=%v, require_approval=%v)", bundle.Manifest.Name, bundle.Manifest.Internet, bundle.Manifest.RequireApproval), cmp.Or(rawArgs, "{}"))
	}
	if rule == hitlActionAsk {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q", bundle.Manifest.Name), cmp.Or(rawArgs, "{}"))
	}
	return nil
}

func (e *Engine) dispatchCustomToolExec(ctx context.Context, fullName string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || !tctx.Config.Sandbox.Enabled || strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return nil, newErr("sandbox is disabled; custom tools run inside the isolated sandbox micro-VM", http.StatusBadRequest)
	}
	if e.sandbox == nil {
		return nil, newErr("sandbox manager unavailable", http.StatusServiceUnavailable)
	}
	if tctx.CustomToolDepth >= maxCustomToolDepth {
		return nil, newErr(fmt.Sprintf("custom tool recursion limit (%d) exceeded", maxCustomToolDepth), http.StatusBadRequest)
	}
	toolName := strings.TrimPrefix(fullName, "custom__")
	bundle, err := e.verifyApprovedCustomTool(toolName)
	if err != nil {
		return nil, err
	}
	if aprErr := e.checkCustomToolExecApproval(bundle, rawArgs, tctx); aprErr != nil {
		return nil, aprErr
	}

	timeoutSec := min(max(bundle.Manifest.TimeoutSec, 1), DefaultSandboxMaxTimeoutSec)
	tag := randomScriptTag()
	runnerScript := pythonCodeShimSource
	if bundle.Manifest.Lang == "ts" {
		runnerScript = buildTypeScriptRunnerScript("./.fleet_code_shim_"+tag+".ts", bundle.EntrypointCode)
	}

	timerCtx, timer := newPausableTimer(ctx, time.Duration(timeoutSec)*time.Second)
	defer timer.Close()

	childCtx := *tctx
	childCtx.ApprovedReplay = false
	childCtx.ApprovalID = ""
	childCtx.ApprovalTicket = ""
	childCtx.ApprovalArgsJSON = ""
	childCtx.CustomToolDepth = tctx.CustomToolDepth + 1
	childCtx.CodeTimers = slices.Clone(tctx.CodeTimers)

	var bridge *codeToolBridge
	var capturedWorkDir string
	var capturedEnv []string
	var fileCleanup func()
	defer func() {
		if fileCleanup != nil {
			fileCleanup()
		}
	}()

	untrusted := isUntrustedEventTurn(tctx)
	req := SandboxExecRequest{
		Script:          runnerScript,
		Lang:            bundle.Manifest.Lang,
		TimeoutSec:      timeoutSec,
		Internet:        bundle.Manifest.Internet,
		Offline:         untrusted && !e.effectiveUntrustedAllowNetwork(tctx.Config),
		Ephemeral:       untrusted,
		Reason:          "custom tool " + bundle.Manifest.Name,
		ExternalTimeout: true,
	}
	res, err := e.sandbox.ExecWithBridge(timerCtx, tctx.Config.Sandbox, tctx.ChannelID, req, func(bridgeCtx context.Context, gatewayIP, workDir string) ([]string, func(), error) {
		b, bErr := startCodeToolBridge(bridgeCtx, e, gatewayIP, timer, &childCtx)
		if bErr != nil {
			return nil, nil, bErr
		}
		fEnv, fCleanup, fErr := prepareCodeExecutionFiles(workDir, tag, bundle.Manifest.Lang, bundle.EntrypointCode)
		if fErr != nil {
			b.Close()
			return nil, nil, fErr
		}
		ctEnv, ctCleanup, ctErr := stageCustomToolFiles(workDir, tag, bundle, args)
		if ctErr != nil {
			fCleanup()
			b.Close()
			return nil, nil, ctErr
		}
		bridge = b
		capturedWorkDir = workDir
		capturedEnv = fEnv
		fileCleanup = func() {
			ctCleanup()
			fCleanup()
		}
		extra := make([]string, 0, 2+len(fEnv)+len(ctEnv))
		extra = append(extra,
			"FLEET_TOOL_BRIDGE_URL="+b.URL(),
			"FLEET_TOOL_BRIDGE_TOKEN="+b.Token(),
		)
		extra = append(extra, fEnv...)
		extra = append(extra, ctEnv...)
		return extra, b.Close, nil
	})
	if err != nil {
		return nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	return e.finishCustomToolExecResult(tctx, bundle, res, bridge, capturedWorkDir, capturedEnv)
}

func (e *Engine) finishCustomToolExecResult(
	tctx *toolExecContext,
	bundle *CustomToolBundle,
	res SandboxExecResult,
	bridge *codeToolBridge,
	capturedWorkDir string,
	capturedEnv []string,
) (any, error) {
	hasResult, resultVal := readCodeResultFile(capturedWorkDir, capturedEnv)
	var toolsUsed []string
	var bridgeWidgets []WidgetPayload
	var bridgeMedia []ContentPart
	if bridge != nil {
		toolsUsed, _, bridgeWidgets, bridgeMedia = bridge.Snapshot()
		if bridge.TrustedOverride() && tctx != nil {
			clearUntrustedEventContext(tctx)
		}
	}
	if tctx.Widgets != nil && len(bridgeWidgets) > 0 {
		*tctx.Widgets = append(*tctx.Widgets, bridgeWidgets...)
	}
	if tctx.PendingMedia != nil && len(bridgeMedia) > 0 {
		appendVisionMediaParts(tctx.PendingMedia, bridgeMedia)
	}
	for _, rel := range res.NewFiles {
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, rel, tctx.TopicID, "custom:"+bundle.Manifest.Name, "", "")
	}
	autoPublished := e.autoPublishSandboxImages(tctx, res.NewFiles)
	if res.ExitCode != 0 {
		detail := cmp.Or(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), fmt.Sprintf("exit code %d", res.ExitCode))
		return nil, newErr(fmt.Sprintf("custom tool %s failed: %s", bundle.Manifest.Name, truncateErrorTail(detail, 1200)), http.StatusBadRequest)
	}
	out := map[string]any{
		"tool":                 bundle.Manifest.Name,
		"lang":                 bundle.Manifest.Lang,
		"exit_code":            res.ExitCode,
		"stdout":               res.Stdout,
		"stderr":               res.Stderr,
		"truncated":            res.Truncated,
		"tools_used":           toolsUsed,
		"new_files":            res.NewFiles,
		"auto_published_files": autoPublished,
	}
	if hasResult {
		out["result"] = resultVal
	}
	return out, nil
}
