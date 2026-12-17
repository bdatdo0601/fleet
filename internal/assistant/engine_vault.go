package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/vault"
)

// Vault returns the active path-jailed Vault instance.
func (e *Engine) Vault() (*Vault, error) { return e.vault() }

func (e *Engine) vault() (*Vault, error) {
	cfg := e.Config()
	v, err := OpenVault(ResolveVaultRoot(cfg.VaultPath, e.vaultDir))
	if err != nil {
		return nil, err
	}
	snap := e.currentPluginSnapshot()
	if len(snap.Skills) > 0 {
		v.ExtraSkills = append(v.ExtraSkills, snap.Skills...)
	}
	return v, nil
}

// ResolveVault opens the primary "agent" vault.
func (e *Engine) ResolveVault(name string) (*Vault, VaultTarget, error) {
	cfg := e.Config()
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" || target == PrimaryVaultName {
		v, err := e.vault()
		if err != nil {
			return nil, VaultTarget{}, err
		}
		return v, VaultTarget{
			Name:          PrimaryVaultName,
			Path:          v.Root,
			AutoWriteDirs: append([]string(nil), cfg.AutoWriteDirs...),
		}, nil
	}
	return nil, VaultTarget{}, newErr(fmt.Sprintf("unknown vault %q (personal vaults are managed via plugins such as big-boi)", name), http.StatusNotFound)
}

// SearchVaults searches Markdown notes in the primary agent vault ("all", "agent", or empty).
func (e *Engine) SearchVaults(vaultName, query string, limit int) ([]VaultSearchHit, error) {
	return e.SearchVaultsContext(context.Background(), vaultName, query, limit)
}

// SearchVaultsContext searches Markdown notes with caller context in the primary agent vault.
func (e *Engine) SearchVaultsContext(ctx context.Context, vaultName, query string, limit int) ([]VaultSearchHit, error) {
	return e.SearchVaultsWithOptions(ctx, vaultName, query, limit, VaultSearchOptions{})
}

// SearchVaultsWithOptions searches Markdown notes with path_prefix and raw/ visibility options.
func (e *Engine) SearchVaultsWithOptions(ctx context.Context, vaultName, query string, limit int, opts VaultSearchOptions) ([]VaultSearchHit, error) {
	normPrefix, err := vault.NormalizeVaultPrefix(opts.PathPrefix)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	target := strings.ToLower(strings.TrimSpace(vaultName))
	if target == "all" {
		target = PrimaryVaultName
	}
	v, mount, err := e.ResolveVault(target)
	if err != nil {
		return nil, err
	}
	stampVault := func(hits []VaultSearchHit) []VaultSearchHit {
		for i := range hits {
			hits[i].Vault = mount.Name
		}
		return hits
	}
	if vault.IsRawVaultPath(normPrefix) {
		hits, sErr := v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: normPrefix, IncludeRaw: true})
		if sErr != nil {
			return nil, sErr
		}
		return stampVault(hits), nil
	}
	idxCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	e.maybeSyncVaultIndex(idxCtx, mount.Name)
	hits, iErr := e.SearchVaultIndexWithPrefix(idxCtx, mount.Name, query, normPrefix, limit, e.Config().Embeddings)
	cancel()
	if iErr == nil && len(hits) > 0 {
		if opts.IncludeRaw && normPrefix == "" && len(hits) < limit {
			if rawHits, rErr := v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: "raw", IncludeRaw: true}); rErr == nil {
				seen := make(map[string]struct{}, len(hits))
				for _, h := range hits {
					seen[strings.ToLower(h.Path)] = struct{}{}
				}
				for _, rh := range stampVault(rawHits) {
					if len(hits) >= limit {
						break
					}
					key := strings.ToLower(rh.Path)
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					hits = append(hits, rh)
				}
			}
		}
		return hits, nil
	}
	hits, err = v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: normPrefix, IncludeRaw: opts.IncludeRaw})
	if err != nil {
		return nil, err
	}
	return stampVault(hits), nil
}

// ListVaultFiles lists files in the primary agent vault ("all", "agent", or empty).
func (e *Engine) ListVaultFiles(vaultName, query string, limit int) ([]VaultFileInfo, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	return e.ListVaultFilesWithPrefix(vaultName, "", query, limit)
}

// ListVaultFilesWithPrefix lists files in the primary agent vault scoped to an optional directory prefix.
func (e *Engine) ListVaultFilesWithPrefix(vaultName, prefix, query string, limit int) ([]VaultFileInfo, error) {
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	target := strings.ToLower(strings.TrimSpace(vaultName))
	if target == "all" {
		target = PrimaryVaultName
	}
	v, mount, err := e.ResolveVault(target)
	if err != nil {
		return nil, err
	}
	files, err := v.ListFilesWithPrefix(prefix, query, limit)
	if err != nil {
		return nil, err
	}
	for i := range files {
		files[i].Vault = mount.Name
	}
	slices.SortFunc(files, func(a, b VaultFileInfo) int {
		if a.ModTimeNs != b.ModTimeNs {
			return cmp.Compare(b.ModTimeNs, a.ModTimeNs)
		}
		return cmp.Compare(a.Path, b.Path)
	})
	if len(files) > limit {
		files = files[:limit]
	}
	return files, nil
}
