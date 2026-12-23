package toolplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
)

var pathParamRE = regexp.MustCompile(`\{([a-zA-Z0-9_.-]+)\}`)

// CompileOpenAPIPack compiles an OpenAPI 3.x JSON document into typed query/mutation ToolDefs.
func CompileOpenAPIPack(slug, accountRef string, docBytes []byte) ([]ToolDef, string, error) {
	var doc struct {
		Info struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"info"`
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Summary     string `json:"summary"`
			Description string `json:"description"`
			Parameters  []struct {
				Name     string         `json:"name"`
				In       string         `json:"in"`
				Required bool           `json:"required"`
				Schema   map[string]any `json:"schema"`
			} `json:"parameters"`
			RequestBody *struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, "", newErr(400, "invalid_openapi", "failed to parse OpenAPI JSON: "+err.Error())
	}
	baseURL := ""
	if len(doc.Servers) > 0 {
		baseURL = strings.TrimRight(strings.TrimSpace(doc.Servers[0].URL), "/")
	}
	var tools []ToolDef
	for path, methods := range doc.Paths {
		for method, op := range methods {
			m := strings.ToUpper(strings.TrimSpace(method))
			switch m {
			case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			default:
				continue
			}
			effect := EffectMutation
			if m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions {
				effect = EffectQuery
			}
			name := sanitizeToolName(op.OperationID)
			if name == "" {
				name = sanitizeToolName(strings.ToLower(m) + "_" + strings.Trim(path, "/"))
			}
			props := make(map[string]any)
			var reqFields []string
			for _, pr := range op.Parameters {
				schema := pr.Schema
				if schema == nil {
					schema = map[string]any{"type": "string"}
				}
				props[pr.Name] = schema
				if pr.Required {
					reqFields = append(reqFields, pr.Name)
				}
			}
			if op.RequestBody != nil {
				if ct, ok := op.RequestBody.Content["application/json"]; ok && len(ct.Schema) > 0 {
					props["body"] = ct.Schema
				}
			}
			inputSchema := map[string]any{"type": "object", "properties": props}
			if len(reqFields) > 0 {
				inputSchema["required"] = reqFields
			}
			desc := strings.TrimSpace(op.Summary)
			if desc == "" {
				desc = strings.TrimSpace(op.Description)
			}
			if desc == "" {
				desc = m + " " + path
			}
			tools = append(tools, ToolDef{
				ID:          slug + "." + name,
				Pack:        slug,
				Name:        name,
				Description: desc,
				Effect:      effect,
				Destructive: m == http.MethodDelete,
				Internet:    true,
				InputSchema: inputSchema,
				HTTPMethod:  m,
				HTTPPath:    path,
				BaseURL:     baseURL,
			})
		}
	}
	_ = accountRef
	return tools, baseURL, nil
}

// LoadOpenAPIFromFile loads and compiles an OpenAPI spec stored inside a pack directory.
func LoadOpenAPIFromFile(pack Pack, filePath string) ([]ToolDef, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	tools, _, err := CompileOpenAPIPack(pack.Slug, pack.AccountRef, raw)
	return tools, err
}

func (svc *Service) invokeOpenAPITool(ctx context.Context, pack Pack, tool ToolDef, args map[string]any) (any, error) {
	targetPath := tool.HTTPPath
	used := make(map[string]bool)
	targetPath = pathParamRE.ReplaceAllStringFunc(targetPath, func(tok string) string {
		key := tok[1 : len(tok)-1]
		if val, ok := args[key]; ok {
			used[key] = true
			return url.PathEscape(fmt.Sprint(val))
		}
		return tok
	})
	fullURL := strings.TrimRight(tool.BaseURL, "/") + targetPath
	u, err := url.Parse(fullURL)
	if err != nil {
		return nil, newErr(400, "invalid_url", "invalid OpenAPI URL")
	}
	var bodyStr string
	q := u.Query()
	for k, v := range args {
		if used[k] {
			continue
		}
		if k == "body" {
			b, _ := json.Marshal(v)
			bodyStr = string(b)
			continue
		}
		if tool.HTTPMethod == http.MethodGet || tool.HTTPMethod == http.MethodDelete || tool.HTTPMethod == http.MethodHead {
			q.Set(k, fmt.Sprint(v))
		} else if bodyStr == "" {
			b, _ := json.Marshal(args)
			bodyStr = string(b)
			break
		}
	}
	u.RawQuery = q.Encode()
	hdrs := make(http.Header)
	if bodyStr != "" {
		hdrs.Set("Content-Type", "application/json")
	}
	resp, err := svc.secretProxy.FetchWithAccount(ctx, pack.AccountRef, tool.HTTPMethod, u.String(), hdrs, bodyStr)
	if err != nil {
		return nil, err
	}
	if resp.Status >= 400 {
		return nil, newErr(resp.Status, "upstream_error", fmt.Sprintf("HTTP %d: %s", resp.Status, truncateStr(resp.Body, 400)))
	}
	var parsed any
	if json.Unmarshal([]byte(resp.Body), &parsed) == nil {
		return parsed, nil
	}
	return resp.Body, nil
}

func sanitizeToolName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}
