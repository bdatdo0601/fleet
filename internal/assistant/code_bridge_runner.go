package assistant

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func prepareCodeExecutionFiles(workDir, tag, lang, userCode string) (extraEnv []string, cleanup func(), err error) {
	resolvedWork := workDir
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		resolvedWork = realWork
	}
	resultName := ".fleet_code_res_" + tag + ".json"
	resultHostPath := filepath.Join(resolvedWork, resultName)

	if normalizeCodeLang(lang) == "ts" {
		shimName := ".fleet_code_shim_" + tag + ".ts"
		shimHostPath := filepath.Join(resolvedWork, shimName)
		if wErr := os.WriteFile(shimHostPath, []byte(tsCodeShimSource), 0o644); wErr != nil {
			return nil, nil, wErr
		}
		extraEnv = []string{
			"FLEET_CODE_RESULT_PATH=" + resultHostPath,
		}
		cleanup = func() {
			_ = os.Remove(shimHostPath)
			_ = os.Remove(resultHostPath)
		}
		return extraEnv, cleanup, nil
	}

	userName := ".fleet_code_user_" + tag + ".py"
	userHostPath := filepath.Join(resolvedWork, userName)
	if wErr := os.WriteFile(userHostPath, []byte(userCode), 0o644); wErr != nil {
		return nil, nil, wErr
	}
	extraEnv = []string{
		"FLEET_USER_SCRIPT_PATH=" + userHostPath,
		"FLEET_CODE_RESULT_PATH=" + resultHostPath,
	}
	cleanup = func() {
		_ = os.Remove(userHostPath)
		_ = os.Remove(resultHostPath)
	}
	return extraEnv, cleanup, nil
}

func buildTypeScriptRunnerScript(shimRelImport, userCode string) string {
	var imports []string
	var bodyLines []string
	lines := strings.Split(strings.ReplaceAll(userCode, "\r\n", "\n"), "\n")
	inHeader := true
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if inHeader && (trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "import ")) {
			if strings.HasPrefix(trimmed, "import ") {
				imports = append(imports, line)
				continue
			}
		} else {
			inHeader = false
		}
		bodyLines = append(bodyLines, line)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "import { ToolError, tools, tools_search, tools_info, session, fleet, vault, host, sandbox, skill, custom, custom_admin, action_admin, config, mcp_admin, mcp, creds, timer, ui, util, ARGS, __writeResult } from %q;\n", shimRelImport)
	for _, imp := range imports {
		b.WriteString(imp)
		b.WriteByte('\n')
	}
	b.WriteString("const __fleet_main = async (): Promise<unknown> => {\n")
	b.WriteString(strings.Join(bodyLines, "\n"))
	b.WriteString("\n};\n")
	b.WriteString("try {\n  const __res = await __fleet_main();\n  await __writeResult(__res);\n} catch (err) {\n  console.error(err instanceof Error ? (err.stack || err.message) : String(err));\n  process.exit(1);\n}\n")
	return b.String()
}

func readCodeResultFile(workDir string, extraEnv []string) (hasResult bool, result any) {
	var resultPath string
	for _, kv := range extraEnv {
		if after, ok := strings.CutPrefix(kv, "FLEET_CODE_RESULT_PATH="); ok {
			resultPath = after
			break
		}
	}
	if resultPath == "" {
		return false, nil
	}
	rootDir := workDir
	if realWork, rErr := filepath.EvalSymlinks(rootDir); rErr == nil {
		rootDir = realWork
	}
	var rel string
	if filepath.IsAbs(resultPath) {
		cand, rErr := filepath.Rel(rootDir, resultPath)
		if rErr == nil && cand != "" && cand != "." && cand != ".." && !strings.HasPrefix(cand, ".."+string(filepath.Separator)) {
			rel = cand
		}
	}
	if rel == "" {
		var cErr error
		rel, cErr = cleanWorkRelPath(resultPath)
		if cErr != nil || rel == "." {
			return false, nil
		}
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return false, nil
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(rel)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
		return false, nil
	}
	f, err := root.Open(rel)
	if err != nil {
		return false, nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBridgeRequestBytes+1))
	if err != nil || len(raw) > maxBridgeRequestBytes {
		return false, nil
	}
	var env struct {
		HasResult bool `json:"has_result"`
		Result    any  `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false, nil
	}
	return env.HasResult, env.Result
}
