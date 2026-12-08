# shellcheck shell=sh

prepend_path_dir() {
	if [ -d "$1" ]; then
		case ":$PATH:" in
		*":$1:"*) ;;
		*) PATH="$1:$PATH" ;;
		esac
	fi
}

setup_hook_path() {
	prepend_path_dir "/usr/local/libexec/fleet"
	prepend_path_dir "/usr/local/bin"
	prepend_path_dir "/opt/homebrew/bin"
	prepend_path_dir "$HOME/.local/share/proto/shims"
	prepend_path_dir "$HOME/go/bin"
	if command -v go >/dev/null 2>&1; then
		gopath=$(go env GOPATH 2>/dev/null || true)
		if [ -n "$gopath" ]; then
			prepend_path_dir "$gopath/bin"
		fi
	fi
	export PATH
}

require_tool() {
	if ! command -v "$1" >/dev/null 2>&1; then
		printf 'Missing required tool %s. Install with: %s\n' "$1" "$2" >&2
		return 1
	fi
}

check_ci_tools() {
	require_tool go "install Go (see go.mod)"
	require_tool golangci-lint "brew install golangci-lint"
	require_tool deadcode "go install golang.org/x/tools/cmd/deadcode@latest"
	require_tool node "install Node 22"
	require_tool shellcheck "brew install shellcheck"
	require_tool nebula-cert "brew install nebula (or fleet join/init for /usr/local/libexec/fleet)"
}

run_without_git_env() {
	(
		unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_PREFIX GIT_NAMESPACE
		"$@"
	)
}
