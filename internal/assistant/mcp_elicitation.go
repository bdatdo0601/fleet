package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
)

// MCPElicitationOption represents a single server-provided approval choice.
type MCPElicitationOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// MCPElicitationChallenge holds a stateless 2026-07-28 form elicitation prompt returned by an MCP server.
type MCPElicitationChallenge struct {
	ServerName   string                 `json:"server_name"`
	FullToolName string                 `json:"full_tool_name"`
	RemoteTool   string                 `json:"remote_tool"`
	RequestKey   string                 `json:"request_key"`
	FieldName    string                 `json:"field_name"`
	Title        string                 `json:"title,omitempty"`
	Message      string                 `json:"message,omitempty"`
	RequestState string                 `json:"request_state"`
	Options      []MCPElicitationOption `json:"options,omitempty"`
	Arguments    map[string]any         `json:"arguments,omitempty"`
}

// MCPElicitationRequiredError is returned when an MCP server responds with resultType="input_required".
type MCPElicitationRequiredError struct {
	Challenge MCPElicitationChallenge
}

func (e *MCPElicitationRequiredError) Error() string {
	return fmt.Sprintf("MCP server %s requested confirmation for %s", e.Challenge.ServerName, e.Challenge.RemoteTool)
}

// BuildMCPElicitationResponses formats params.inputResponses for a 2026-07-28 stateless retry call.
func BuildMCPElicitationResponses(requestKey, fieldName, action, choice string) map[string]any {
	rKey := cmp.Or(strings.TrimSpace(requestKey), "approval_choice")
	fName := cmp.Or(strings.TrimSpace(fieldName), rKey)
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "accept" && strings.TrimSpace(choice) != "" {
		return map[string]any{
			rKey: map[string]any{
				"action":  "accept",
				"content": map[string]any{fName: strings.TrimSpace(choice)},
			},
		}
	}
	return map[string]any{
		rKey: map[string]any{
			"action": cmp.Or(act, "cancel"),
		},
	}
}

// PickAutoAllowElicitationChoice chooses the safest allow option when auto-approve is active.
func PickAutoAllowElicitationChoice(options []MCPElicitationOption) string {
	for _, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt.Value), "ALLOW_ONCE") {
			return opt.Value
		}
	}
	for _, opt := range options {
		up := strings.ToUpper(strings.TrimSpace(opt.Value))
		if up != "" && !strings.HasPrefix(up, "DENY_") {
			return opt.Value
		}
	}
	return ""
}

func parseMCPElicitationChallenge(raw json.RawMessage, serverName, fullTool, remoteTool string, args map[string]any) (MCPElicitationChallenge, bool) {
	var env struct {
		ResultType    string                     `json:"resultType"`
		RequestState  string                     `json:"requestState"`
		InputRequests map[string]json.RawMessage `json:"inputRequests"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.ResultType != "input_required" || strings.TrimSpace(env.RequestState) == "" || len(env.InputRequests) == 0 {
		return MCPElicitationChallenge{}, false
	}
	reqKey := selectInputRequestKey(env.InputRequests)
	if reqKey == "" {
		return MCPElicitationChallenge{}, false
	}
	var reqObj struct {
		Method string `json:"method"`
		Params struct {
			Mode            string `json:"mode"`
			Message         string `json:"message"`
			RequestedSchema struct {
				Properties map[string]struct {
					Title     string   `json:"title"`
					Enum      []string `json:"enum"`
					EnumNames []string `json:"enumNames"`
					OneOf     []struct {
						Const string `json:"const"`
						Title string `json:"title"`
					} `json:"oneOf"`
				} `json:"properties"`
			} `json:"requestedSchema"`
		} `json:"params"`
	}
	if err := json.Unmarshal(env.InputRequests[reqKey], &reqObj); err != nil {
		return MCPElicitationChallenge{}, false
	}
	if reqObj.Method != "elicitation/create" || (reqObj.Params.Mode != "" && reqObj.Params.Mode != "form") {
		return MCPElicitationChallenge{}, false
	}
	fieldName := selectSchemaFieldName(reqKey, reqObj.Params.RequestedSchema.Properties)
	prop := reqObj.Params.RequestedSchema.Properties[fieldName]
	options := make([]MCPElicitationOption, 0, len(prop.Enum)+len(prop.OneOf))
	if len(prop.Enum) > 0 {
		for i, val := range prop.Enum {
			lbl := val
			if i < len(prop.EnumNames) && strings.TrimSpace(prop.EnumNames[i]) != "" {
				lbl = prop.EnumNames[i]
			}
			options = append(options, MCPElicitationOption{Value: val, Label: lbl})
		}
	} else {
		for _, item := range prop.OneOf {
			options = append(options, MCPElicitationOption{Value: item.Const, Label: cmp.Or(item.Title, item.Const)})
		}
	}
	return MCPElicitationChallenge{
		ServerName:   serverName,
		FullToolName: fullTool,
		RemoteTool:   remoteTool,
		RequestKey:   reqKey,
		FieldName:    cmp.Or(fieldName, reqKey),
		Title:        cmp.Or(strings.TrimSpace(prop.Title), "Confirm "+fullTool),
		Message:      strings.TrimSpace(reqObj.Params.Message),
		RequestState: env.RequestState,
		Options:      options,
		Arguments:    maps.Clone(args),
	}, true
}

func selectInputRequestKey(reqs map[string]json.RawMessage) string {
	if _, ok := reqs["approval_choice"]; ok {
		return "approval_choice"
	}
	keys := make([]string, 0, len(reqs))
	for k := range reqs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func selectSchemaFieldName[V any](preferred string, props map[string]V) string {
	if _, ok := props[preferred]; ok {
		return preferred
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}
