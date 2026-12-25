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

var gqlIdentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateRawGraphQLQuery(tool ToolDef, rawQuery string) error {
	// Strip comments and string literals before inspecting operation keywords so mutation/subscription cannot sneak past EffectQuery.
	var stripped strings.Builder
	inComment := false
	inStr := false
	escaped := false
	for i := 0; i < len(rawQuery); i++ {
		ch := rawQuery[i]
		if inComment {
			if ch == '\n' {
				inComment = false
				stripped.WriteByte('\n')
			}
			continue
		}
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '#' {
			inComment = true
			continue
		}
		if ch == '"' {
			inStr = true
			stripped.WriteByte(' ')
			continue
		}
		stripped.WriteByte(ch)
	}
	cleaned := stripped.String()
	if tool.Effect == EffectQuery || strings.EqualFold(tool.GQLOp, "query") {
		if regexp.MustCompile(`(?i)\b(mutation|subscription)\b`).MatchString(cleaned) {
			return newErr(403, "graphql_mutation_denied", "mutation/subscription operations are forbidden on read-only GraphQL query tools")
		}
	}
	if tool.GQLField != "" && !regexp.MustCompile(`\b`+regexp.QuoteMeta(tool.GQLField)+`\b`).MatchString(cleaned) {
		return newErr(403, "graphql_field_mismatch", fmt.Sprintf("GraphQL query must target field %q", tool.GQLField))
	}
	return nil
}

func (svc *Service) invokeGraphQLTool(ctx context.Context, pack Pack, tool ToolDef, args map[string]any) (any, error) {
	var body string
	if rawQuery, ok := args["query"].(string); ok && strings.TrimSpace(rawQuery) != "" {
		if err := validateRawGraphQLQuery(tool, rawQuery); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(map[string]any{"query": rawQuery, "variables": args["variables"]})
		body = string(b)
	} else {
		var allowedProps map[string]any
		if tool.InputSchema != nil {
			allowedProps, _ = tool.InputSchema["properties"].(map[string]any)
		}
		keys := make([]string, 0, len(args))
		for k := range args {
			if !gqlIdentRE.MatchString(k) {
				return nil, newErr(400, "invalid_graphql_arg", fmt.Sprintf("invalid GraphQL argument name %q", k))
			}
			if len(allowedProps) > 0 {
				if _, ok := allowedProps[k]; !ok {
					return nil, newErr(400, "unknown_graphql_arg", fmt.Sprintf("undeclared GraphQL argument %q", k))
				}
			}
			keys = append(keys, k)
		}
		var argDefs, argRefs []string
		for _, k := range keys {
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
