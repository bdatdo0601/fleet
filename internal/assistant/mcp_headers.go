package assistant

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

func encodeMCPHeaderValue(val string) string {
	needsBase64 := strings.HasPrefix(val, "=?base64?") && strings.HasSuffix(val, "?=")
	if !needsBase64 && val != "" && (val[0] == ' ' || val[0] == '\t' || val[len(val)-1] == ' ' || val[len(val)-1] == '\t') {
		needsBase64 = true
	}
	if !needsBase64 {
		for i := 0; i < len(val); i++ {
			b := val[i]
			if b != '\t' && (b < 0x20 || b > 0x7E) {
				needsBase64 = true
				break
			}
		}
	}
	if needsBase64 {
		return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(val)) + "?="
	}
	return val
}

func isValidHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		if isAlphaNum {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

func formatMCPHeaderParamValue(propType string, v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if propType == "" || propType == "string" {
		if s, ok := v.(string); ok {
			return s, true
		}
		if propType == "string" {
			return "", false
		}
	}
	if propType == "" || propType == "boolean" {
		if b, ok := v.(bool); ok {
			return strconv.FormatBool(b), true
		}
		if propType == "boolean" {
			return "", false
		}
	}
	if propType == "" || propType == "integer" {
		return formatMCPIntegerParam(v)
	}
	return "", false
}

func formatMCPIntegerParam(v any) (string, bool) {
	const maxSafeInt = (1 << 53) - 1
	switch n := v.(type) {
	case int:
		return strconv.Itoa(n), true
	case int64:
		return strconv.FormatInt(n, 10), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return strconv.FormatInt(i, 10), true
		}
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n && math.Abs(n) <= maxSafeInt {
			return strconv.FormatInt(int64(n), 10), true
		}
	}
	return "", false
}

func walkMCPHeaderParams(props, curArgs map[string]any, headers map[string]string) {
	for name, rawProp := range props {
		propMap, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		val, exists := curArgs[name]
		if !exists || val == nil {
			continue
		}
		if nestedProps, ok := propMap["properties"].(map[string]any); ok {
			if nestedArgs, ok := val.(map[string]any); ok {
				walkMCPHeaderParams(nestedProps, nestedArgs, headers)
			}
			continue
		}
		hdrName, _ := propMap["x-mcp-header"].(string)
		if !isValidHTTPToken(hdrName) {
			continue
		}
		propType, _ := propMap["type"].(string)
		if strVal, ok := formatMCPHeaderParamValue(propType, val); ok {
			headers["Mcp-Param-"+hdrName] = encodeMCPHeaderValue(strVal)
		}
	}
}

func collectMCPHeaderParams(schema, args map[string]any) map[string]string {
	if len(schema) == 0 || len(args) == 0 {
		return nil
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	out := make(map[string]string)
	walkMCPHeaderParams(props, args, out)
	if len(out) == 0 {
		return nil
	}
	return out
}
