package system

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Git exports GIT_DIR to hooks. If the pre-push hook runs `make check` with it
// set, tests that run git in temp dirs commit, configure, and push against the
// real repository instead. The hook must clear that env before running make.
func TestPrePushHookClearsGitEnvBeforeChecks(t *testing.T) {
	hooksDir := filepath.Join("..", "..", ".githooks")
	leaked := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
	}

	cmd := exec.Command("sh", "-c", `. "$1" && run_without_git_env env`, "sh", filepath.Join(hooksDir, "_common.sh"))
	cmd.Env = os.Environ()
	for _, name := range leaked {
		cmd.Env = append(cmd.Env, name+"=/leaked/from/hook")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("source _common.sh and run_without_git_env: %v\n%s", err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		for _, name := range leaked {
			if strings.HasPrefix(line, name+"=") {
				t.Errorf("run_without_git_env left %s set", line)
			}
		}
	}

	prePush, err := os.ReadFile(filepath.Join(hooksDir, "pre-push"))
	if err != nil {
		t.Fatal(err)
	}
	makeCalls := 0
	for line := range strings.SplitSeq(string(prePush), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "make ") {
			makeCalls++
			if !strings.HasPrefix(trimmed, "run_without_git_env make ") {
				t.Errorf("pre-push runs make without run_without_git_env: %q", trimmed)
			}
		}
	}
	if makeCalls == 0 {
		t.Fatal("expected at least one make invocation in pre-push")
	}
}

func TestHookPathIncludesFleetLibexec(t *testing.T) {
	commonPath := filepath.Join("..", "..", ".githooks", "_common.sh")
	data, err := os.ReadFile(commonPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `prepend_path_dir "/usr/local/libexec/fleet"`) {
		t.Fatalf("%s missing /usr/local/libexec/fleet in setup_hook_path", commonPath)
	}

	fakeLibexec := filepath.Join(t.TempDir(), "libexec")
	if err := os.MkdirAll(fakeLibexec, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1" && prepend_path_dir "$2" && printf '%s' "$PATH"`, "sh", commonPath, fakeLibexec)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("prepend_path_dir failed: %v\n%s", err, out)
	}
	if !strings.HasPrefix(string(out), fakeLibexec+":") {
		t.Fatalf("expected PATH to start with %q, got %q", fakeLibexec+":", string(out))
	}
}
