package assistant

import (
	"crypto/sha256"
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
	"sort"
	"strings"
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
