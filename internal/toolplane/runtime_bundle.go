package toolplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/codemode"
)

// BundleManifest describes a versioned Bundle Pack stored in ~/.fleet/toolplane/packs/<slug>/pack.json.
type BundleManifest struct {
	Slug        string              `json:"slug"`
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	Version     string              `json:"version"`
	Runtime     PackRuntime         `json:"runtime"` // bundle | openapi | graphql | mcp
	Lang        string              `json:"lang,omitempty"`
	Entrypoint  string              `json:"entrypoint,omitempty"`
	Endpoint    string              `json:"endpoint,omitempty"`
	AccountRef  string              `json:"account_ref,omitempty"`
	Exposure    ExposureSpec        `json:"exposure"`
	Approval    ApprovalDefaultSpec `json:"approval"`
	Tools       []ToolDef           `json:"tools,omitempty"`
}

// ComputeDirHash computes a deterministic SHA-256 digest of all files inside dir (excluding .versions).
func ComputeDirHash(dir string) (string, error) {
	var rels []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			if d.Name() == ".versions" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(dir, p)
		if rErr != nil {
			return rErr
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(rels)
	h := sha256.New()
	for _, rel := range rels {
		data, rErr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if rErr != nil {
			return "", rErr
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\n", rel, len(data))
		_, _ = h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var safeBundleVersionRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func validateBundleVersion(v string) (string, error) {
	trimmed := strings.TrimSpace(v)
	if !safeBundleVersionRE.MatchString(trimmed) || strings.Contains(trimmed, "..") {
		return "", newErr(400, "bad_version", fmt.Sprintf("invalid pack version %q", v))
	}
	return trimmed, nil
}

func resolveContainedPackFile(baseDir, rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
		return "", newErr(400, "bad_path", "unsafe pack file path: "+rel)
	}
	baseReal, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		baseReal = filepath.Clean(baseDir)
	}
	full := filepath.Join(baseReal, clean)
	realFull, rErr := filepath.EvalSymlinks(full)
	if rErr != nil {
		return "", rErr
	}
	if realFull != baseReal && !strings.HasPrefix(realFull, strings.TrimSuffix(baseReal, string(filepath.Separator))+string(filepath.Separator)) {
		return "", newErr(403, "path_escape", "pack file escapes pack directory")
	}
	return realFull, nil
}

func stageBundleFiles(stageDir string, manifest BundleManifest, files map[string][]byte) ([]byte, error) {
	mfBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(stageDir, "pack.json"), mfBytes, 0o644); err != nil {
		return nil, err
	}
	for rel, data := range files {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
			return nil, newErr(400, "bad_path", "unsafe pack file path: "+rel)
		}
		dest := filepath.Join(stageDir, clean)
		if mErr := os.MkdirAll(filepath.Dir(dest), 0o755); mErr != nil {
			return nil, mErr
		}
		if wErr := os.WriteFile(dest, data, 0o644); wErr != nil {
			return nil, wErr
		}
	}
	return mfBytes, nil
}

// DeployBundlePack writes files, runs migrations transactionally, pins SHA-256, retains an immutable
// version snapshot, and activates the pack in the catalog. Failed migrations leave the old version active.
func (svc *Service) DeployBundlePack(slug string, manifest BundleManifest, files map[string][]byte) (Pack, error) {
	cleanSlug := NormalizePackSlug(slug)
	if cleanSlug == "" {
		return Pack{}, newErr(400, "bad_request", "pack slug is required")
	}
	manifest.Slug = cleanSlug
	if manifest.Runtime == "" {
		manifest.Runtime = RuntimeBundle
	}
	if manifest.Version == "" {
		manifest.Version = fmt.Sprintf("v%d", time.Now().Unix())
	} else {
		cleanVer, vErr := validateBundleVersion(manifest.Version)
		if vErr != nil {
			return Pack{}, vErr
		}
		manifest.Version = cleanVer
	}
	packDir := filepath.Join(svc.packsDir, cleanSlug)
	stageDir, err := os.MkdirTemp(svc.packsDir, ".stage-"+cleanSlug+"-*")
	if err != nil {
		return Pack{}, err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	mfBytes, err := stageBundleFiles(stageDir, manifest, files)
	if err != nil {
		return Pack{}, err
	}

	// Apply SQLite migrations transactionally BEFORE activating the new version.
	migDir := filepath.Join(stageDir, "migrations")
	dbPath := filepath.Join(svc.dataDir, cleanSlug+".db")
	hasSQLite := false
	if entries, rErr := os.ReadDir(migDir); rErr == nil && len(entries) > 0 {
		hasSQLite = true
		if _, mErr := ApplyPackMigrations(dbPath, migDir); mErr != nil {
			return Pack{}, mErr
		}
	}

	sha, err := ComputeDirHash(stageDir)
	if err != nil {
		return Pack{}, err
	}

	// Copy staged files into immutable version directory and swap active files.
	verDir := filepath.Join(packDir, ".versions", manifest.Version)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		return Pack{}, err
	}
	if err := copyDirContents(stageDir, verDir); err != nil {
		return Pack{}, err
	}
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		return Pack{}, err
	}
	if err := copyDirContents(stageDir, packDir); err != nil {
		return Pack{}, err
	}

	_ = svc.store.RecordPackVersion(PackVersion{
		PackSlug:    cleanSlug,
		Version:     manifest.Version,
		SHA256:      sha,
		ManifestRaw: string(mfBytes),
	})
	pack := Pack{
		Slug:          cleanSlug,
		Title:         manifest.Title,
		Description:   manifest.Description,
		Runtime:       manifest.Runtime,
		ActiveVersion: manifest.Version,
		SHA256:        sha,
		TrustStatus:   "trusted",
		Enabled:       true,
		Endpoint:      manifest.Endpoint,
		AccountRef:    manifest.AccountRef,
		Exposure:      manifest.Exposure,
		Approval:      manifest.Approval,
		HasSQLite:     hasSQLite,
		UpdatedAt:     nowISO(),
	}
	if err := svc.store.SavePackRecord(pack); err != nil {
		return Pack{}, err
	}
	_ = svc.ReloadCatalog(context.Background())
	return pack, nil
}

// RollbackBundlePack atomically switches a Bundle Pack back to a previously retained version.
func (svc *Service) RollbackBundlePack(slug, version string) (Pack, error) {
	cleanSlug := NormalizePackSlug(slug)
	cleanVer, vErr := validateBundleVersion(version)
	if vErr != nil {
		return Pack{}, vErr
	}
	verDir := filepath.Join(svc.packsDir, cleanSlug, ".versions", cleanVer)
	if fi, err := os.Stat(verDir); err != nil || !fi.IsDir() {
		return Pack{}, newErr(404, "version_not_found", fmt.Sprintf("version %q not found for pack %q", version, cleanSlug))
	}
	packDir := filepath.Join(svc.packsDir, cleanSlug)
	if err := copyDirContents(verDir, packDir); err != nil {
		return Pack{}, err
	}
	raw, err := os.ReadFile(filepath.Join(packDir, "pack.json"))
	if err != nil {
		return Pack{}, err
	}
	var mf BundleManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return Pack{}, err
	}
	sha, _ := ComputeDirHash(packDir)
	pack := Pack{
		Slug:          cleanSlug,
		Title:         mf.Title,
		Description:   mf.Description,
		Runtime:       mf.Runtime,
		ActiveVersion: version,
		SHA256:        sha,
		TrustStatus:   "trusted",
		Enabled:       true,
		Endpoint:      mf.Endpoint,
		AccountRef:    mf.AccountRef,
		Exposure:      mf.Exposure,
		Approval:      mf.Approval,
		UpdatedAt:     nowISO(),
	}
	if err := svc.store.SavePackRecord(pack); err != nil {
		return Pack{}, err
	}
	_ = svc.ReloadCatalog(context.Background())
	return pack, nil
}

func copyDirContents(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() && d.Name() == ".versions" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func (svc *Service) invokeBundleTool(ctx context.Context, p Principal, pack Pack, tool ToolDef, args map[string]any) (any, error) {
	packDir := filepath.Join(svc.packsDir, pack.Slug)
	rawMF, err := os.ReadFile(filepath.Join(packDir, "pack.json"))
	if err != nil {
		return nil, newErr(404, "pack_missing", "bundle pack.json not found")
	}
	var mf BundleManifest
	if err := json.Unmarshal(rawMF, &mf); err != nil {
		return nil, err
	}
	// Built-in SQL helper for packs with migrations/
	if tool.Name == "sql" && pack.HasSQLite {
		q, _ := args["query"].(string)
		return QueryPackSQL(filepath.Join(svc.dataDir, pack.Slug+".db"), q, nil, tool.Effect == EffectQuery)
	}
	entry := mf.Entrypoint
	if entry == "" {
		if mf.Lang == "ts" {
			entry = "tools/index.ts"
		} else {
			entry = "tools/index.py"
		}
	}
	entryPath, err := resolveContainedPackFile(packDir, entry)
	if err != nil {
		return nil, newErr(404, "entrypoint_missing", fmt.Sprintf("bundle entrypoint %q invalid or not found", entry))
	}
	codeBytes, err := os.ReadFile(entryPath)
	if err != nil {
		return nil, newErr(404, "entrypoint_missing", fmt.Sprintf("bundle entrypoint %q not found", entry))
	}
	var extraEnv []string
	if pack.AccountRef != "" {
		if prov, ok, _ := svc.lookupProviderForAccount(pack.AccountRef); ok {
			handle := svc.secretProxy.MintHandle(pack.Slug, pack.AccountRef, prov.AllowedHosts, prov.Placement)
			extraEnv = append(extraEnv, "FLEET_SECRET_HANDLE="+handle)
		}
	}
	mergedArgs := map[string]any{"tool": tool.Name, "input": args}
	disp := svc.newBridgeDispatcher(p)
	res, err := codemode.Execute(ctx, svc.runner, codemode.ExecRequest{
		Lang:       mf.Lang,
		Code:       string(codeBytes),
		Offline:    true,
		Ephemeral:  true,
		StateRoot:  svc.stateRoot,
		Args:       mergedArgs,
		ExtraEnv:   extraEnv,
		Dispatcher: disp,
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, newErr(500, "bundle_failed", truncateStr(res.Stderr+res.Stdout, 600))
	}
	if res.HasResult {
		return res.Result, nil
	}
	return res.Stdout, nil
}
