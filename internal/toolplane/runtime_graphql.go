package toolplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
)

var (
	gqlBlockRE = regexp.MustCompile(`(?s)type\s+(Query|Mutation)\s*\{([^}]*)\}`)
	gqlFieldRE = regexp.MustCompile(`(?m)^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:\(([^)]*)\))?\s*:`)
)

// CompileGraphQLSDL compiles a GraphQL SDL schema into typed query/mutation ToolDefs.
func CompileGraphQLSDL(slug, endpoint, sdl string) []ToolDef {
	var tools []ToolDef
	for _, m := range gqlBlockRE.FindAllStringSubmatch(sdl, -1) {
		kind := strings.ToLower(m[1]) // query | mutation
		effect := EffectQuery
		if kind == "mutation" {
			effect = EffectMutation
		}
		for _, fm := range gqlFieldRE.FindAllStringSubmatch(m[2], -1) {
			field := fm[1]
			argList := strings.TrimSpace(fm[2])
			props := make(map[string]any)
			var req []string
			if argList != "" {
				for part := range strings.SplitSeq(argList, ",") {
					name, typ, ok := strings.Cut(strings.TrimSpace(part), ":")
					if !ok {
						continue
					}
					n := strings.TrimSpace(name)
					t := strings.TrimSpace(typ)
					props[n] = map[string]any{"type": gqlTypeToJSONType(t)}
					if strings.HasSuffix(t, "!") {
						req = append(req, n)
					}
				}
			}
			schema := map[string]any{"type": "object", "properties": props}
			if len(req) > 0 {
				schema["required"] = req
			}
			tname := sanitizeToolName(field)
			tools = append(tools, ToolDef{
				ID:          slug + "." + tname,
				Pack:        slug,
				Name:        tname,
				Description: fmt.Sprintf("GraphQL %s %s", kind, field),
				Effect:      effect,
				Internet:    true,
				InputSchema: schema,
				BaseURL:     endpoint,
				GQLOp:       kind,
				GQLField:    field,
			})
		}
	}
	return tools
}

func gqlTypeToJSONType(t string) string {
	clean := strings.Trim(strings.TrimSpace(t), "![] ")
	switch clean {
	case "Int", "Float":
		return "number"
	case "Boolean":
		return "boolean"
	default:
		return "string"
	}
}

// LoadGraphQLFromFile loads schema.graphql and compiles tools.
func LoadGraphQLFromFile(pack Pack, filePath string) ([]ToolDef, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	return CompileGraphQLSDL(pack.Slug, pack.Endpoint, string(raw)), nil
}

func (svc *Service) invokeGraphQLTool(ctx context.Context, pack Pack, tool ToolDef, args map[string]any) (any, error) {
	var body string
	if rawQuery, ok := args["query"].(string); ok && strings.TrimSpace(rawQuery) != "" {
		b, _ := json.Marshal(map[string]any{"query": rawQuery, "variables": args["variables"]})
		body = string(b)
	} else {
		var argDefs, argRefs []string
		for k := range args {
			argDefs = append(argDefs, fmt.Sprintf("$%s: String", k))
			argRefs = append(argRefs, fmt.Sprintf("%s: $%s", k, k))
		}
		defStr := ""
		refStr := ""
		if len(argDefs) > 0 {
			defStr = "(" + strings.Join(argDefs, ", ") + ")"
			refStr = "(" + strings.Join(argRefs, ", ") + ")"
		}
		q := fmt.Sprintf("%s%s { %s%s }", tool.GQLOp, defStr, tool.GQLField, refStr)
		b, _ := json.Marshal(map[string]any{"query": q, "variables": args})
		body = string(b)
	}
	hdrs := http.Header{"Content-Type": []string{"application/json"}}
	endpoint := tool.BaseURL
	if endpoint == "" {
		endpoint = pack.Endpoint
	}
	resp, err := svc.secretProxy.FetchWithAccount(ctx, pack.AccountRef, http.MethodPost, endpoint, hdrs, body)
	if err != nil {
		return nil, err
	}
	if resp.Status >= 400 {
		return nil, newErr(resp.Status, "graphql_http_error", fmt.Sprintf("GraphQL HTTP %d: %s", resp.Status, truncateStr(resp.Body, 400)))
	}
	var parsed any
	if json.Unmarshal([]byte(resp.Body), &parsed) == nil {
		return parsed, nil
	}
	return resp.Body, nil
}
