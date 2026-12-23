package toolplane

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// OPVaultMeta describes a 1Password vault without exposing secrets.
type OPVaultMeta struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OPItemMeta describes a 1Password item summary without exposing secret values.
type OPItemMeta struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Category string `json:"category,omitempty"`
	Vault    string `json:"vault,omitempty"`
}

// OPFieldMeta describes a single field label & op:// reference (never the secret value).
type OPFieldMeta struct {
	Label string `json:"label"`
	Type  string `json:"type,omitempty"`
	Ref   string `json:"ref,omitempty"`
}

// OPItemDetailMeta describes one 1Password item's non-secret metadata and field labels.
type OPItemDetailMeta struct {
	ID       string        `json:"id"`
	Title    string        `json:"title"`
	Category string        `json:"category,omitempty"`
	Vault    string        `json:"vault,omitempty"`
	Fields   []OPFieldMeta `json:"fields,omitempty"`
}

// OnePasswordClient provides first-class in-memory access to 1Password via op-service-account.token.
type OnePasswordClient struct {
	TokenPath string
	ReadFn    func(ctx context.Context, opRef string) (string, error)
}

func (c *OnePasswordClient) opEnv() ([]string, error) {
	tokBytes, err := os.ReadFile(c.TokenPath)
	if err != nil {
		return nil, newErr(503, "op_unavailable", "1Password service account token unavailable")
	}
	tok := strings.TrimSpace(string(tokBytes))
	if tok == "" {
		return nil, newErr(503, "op_unavailable", "1Password service account token is empty")
	}
	return append(os.Environ(), "OP_SERVICE_ACCOUNT_TOKEN="+tok), nil
}

// Read resolves an op://Vault/Item/field reference strictly in memory.
func (c *OnePasswordClient) Read(ctx context.Context, opRef string) (string, error) {
	ref := strings.TrimSpace(opRef)
	if !strings.HasPrefix(ref, "op://") {
		return "", newErr(400, "invalid_op_ref", "op_ref must start with op://")
	}
	if c != nil && c.ReadFn != nil {
		return c.ReadFn(ctx, ref)
	}
	env, err := c.opEnv()
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "op", "read", ref)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "", newErr(502, "op_read_failed", "1Password read failed for "+ref)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// ListVaults returns metadata for accessible 1Password vaults.
func (c *OnePasswordClient) ListVaults(ctx context.Context) ([]OPVaultMeta, error) {
	env, err := c.opEnv()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "op", "vault", "list", "--format=json")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, newErr(502, "op_failed", "failed to list 1Password vaults")
	}
	var vaults []OPVaultMeta
	if err := json.Unmarshal(out, &vaults); err != nil {
		return nil, err
	}
	return vaults, nil
}

// ListItems returns item metadata (no secrets) for a vault.
func (c *OnePasswordClient) ListItems(ctx context.Context, vault string) ([]OPItemMeta, error) {
	env, err := c.opEnv()
	if err != nil {
		return nil, err
	}
	args := []string{"item", "list", "--format=json"}
	if v := strings.TrimSpace(vault); v != "" {
		args = append(args, "--vault", v)
	}
	cmd := exec.CommandContext(ctx, "op", args...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, newErr(502, "op_failed", "failed to list 1Password items")
	}
	var raw []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Category string `json:"category"`
		Vault    struct {
			Name string `json:"name"`
		} `json:"vault"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}
	items := make([]OPItemMeta, 0, len(raw))
	for _, r := range raw {
		items = append(items, OPItemMeta{ID: r.ID, Title: r.Title, Category: r.Category, Vault: r.Vault.Name})
	}
	return items, nil
}

// GetItemMeta returns field labels and op:// references without secret values.
func (c *OnePasswordClient) GetItemMeta(ctx context.Context, item, vault string) (OPItemDetailMeta, error) {
	env, err := c.opEnv()
	if err != nil {
		return OPItemDetailMeta{}, err
	}
	args := []string{"item", "get", strings.TrimSpace(item), "--format=json"}
	if v := strings.TrimSpace(vault); v != "" {
		args = append(args, "--vault", v)
	}
	cmd := exec.CommandContext(ctx, "op", args...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return OPItemDetailMeta{}, newErr(502, "op_failed", "failed to get 1Password item metadata")
	}
	var raw struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Category string `json:"category"`
		Vault    struct {
			Name string `json:"name"`
		} `json:"vault"`
		Fields []struct {
			Label     string `json:"label"`
			Type      string `json:"type"`
			Reference string `json:"reference"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return OPItemDetailMeta{}, err
	}
	detail := OPItemDetailMeta{ID: raw.ID, Title: raw.Title, Category: raw.Category, Vault: raw.Vault.Name}
	for _, f := range raw.Fields {
		if strings.TrimSpace(f.Label) == "" {
			continue
		}
		ref := f.Reference
		if ref == "" && raw.Vault.Name != "" && raw.Title != "" {
			ref = fmt.Sprintf("op://%s/%s/%s", raw.Vault.Name, raw.Title, f.Label)
		}
		detail.Fields = append(detail.Fields, OPFieldMeta{Label: f.Label, Type: f.Type, Ref: ref})
	}
	return detail, nil
}

// StoreItem creates a new 1Password item in vault and returns its metadata (never echoing secrets).
func (c *OnePasswordClient) StoreItem(ctx context.Context, vault, title, category string, fields map[string]string) (OPItemDetailMeta, error) {
	if strings.TrimSpace(vault) == "" || strings.TrimSpace(title) == "" {
		return OPItemDetailMeta{}, newErr(400, "bad_request", "vault and title are required")
	}
	if strings.TrimSpace(category) == "" {
		category = "API_CREDENTIAL"
	}
	env, err := c.opEnv()
	if err != nil {
		return OPItemDetailMeta{}, err
	}
	args := []string{"item", "create", "--category", category, "--vault", vault, "--title", title, "--format=json"}
	for k, v := range fields {
		args = append(args, fmt.Sprintf("%s=%s", k, v))
	}
	cmd := exec.CommandContext(ctx, "op", args...)
	cmd.Env = env
	if _, err := cmd.Output(); err != nil {
		return OPItemDetailMeta{}, newErr(502, "op_failed", "failed to create 1Password item")
	}
	return c.GetItemMeta(ctx, title, vault)
}
