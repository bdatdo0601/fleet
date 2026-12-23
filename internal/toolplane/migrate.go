package toolplane

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
)

// MigrateLegacyState converts legacy _tools/ bundles into versioned Tool Plane Bundle Packs.
func (svc *Service) MigrateLegacyState(ctx context.Context) (map[string]any, error) {
	migratedTools := 0
	toolsDir := filepath.Join(svc.vault.Root, "_tools")
	if entries, err := os.ReadDir(toolsDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			srcDir := filepath.Join(toolsDir, ent.Name())
			rawManifest, mErr := os.ReadFile(filepath.Join(srcDir, "tool.json"))
			if mErr != nil {
				continue
			}
			var legacy struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Lang        string `json:"lang"`
			}
			if json.Unmarshal(rawManifest, &legacy) != nil || legacy.Name == "" {
				continue
			}
			entryName := "run.py"
			if legacy.Lang == "ts" {
				entryName = "run.ts"
			}
			code, cErr := os.ReadFile(filepath.Join(srcDir, entryName))
			if cErr != nil {
				continue
			}
			mf := BundleManifest{
				Slug:        "custom-" + NormalizePackSlug(legacy.Name),
				Title:       legacy.Name,
				Description: legacy.Description,
				Version:     "v1",
				Runtime:     RuntimeBundle,
				Lang:        legacy.Lang,
				Entrypoint:  "tools/" + entryName,
				Exposure:    ExposureSpec{Profile: "personal"},
				Approval:    ApprovalDefaultSpec{Default: "writes_only"},
				Tools: []ToolDef{
					{ID: "custom." + NormalizePackSlug(legacy.Name), Name: NormalizePackSlug(legacy.Name), Description: legacy.Description, Effect: EffectMutation},
				},
			}
			//nolint:contextcheck // DeployBundlePack handles its own catalog reload safely after atomic swap.
			if _, dErr := svc.DeployBundlePack(mf.Slug, mf, map[string][]byte{"tools/" + entryName: code}); dErr == nil {
				migratedTools++
			}
		}
	}
	_ = svc.ReloadCatalog(ctx)
	return map[string]any{"migrated_custom_tools": migratedTools}, nil
}
