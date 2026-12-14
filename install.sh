#!/bin/sh
set -eu

REPO="${FLEET_REPO:-bdatdo0601/fleet}"
VERSION="${FLEET_VERSION:-latest}"
INSTALL_DIR="${FLEET_INSTALL_DIR:-/usr/local/libexec/fleet}"
BIN_DIR="${FLEET_BIN_DIR:-}"
FROM_SOURCE=0
NO_SUDO=0
ALLOW_UNVERIFIED=0
BASE_URL="${FLEET_RELEASE_BASE_URL:-}"
TMP_DIR=""

usage() {
	cat <<'EOF'
Install the fleet binary.

Usage:
  install.sh [options]

Options:
  --repo OWNER/REPO       GitHub repository hosting releases (default: bdatdo0601/fleet)
  --version TAG           Release tag to install, or "latest" (default: latest)
  --install-dir DIR       Target directory for the fleet binary (default: /usr/local/libexec/fleet)
  --bin-dir DIR           Symlink directory (default: /opt/homebrew/bin on macOS if present, else /usr/local/bin)
  --from-source           Build fleet from source using make build (requires Go and Node.js)
  --no-sudo               Do not invoke sudo (target directories must be writable by current user)
  --allow-unverified      Allow installing if neither SHA256SUMS nor manifest.json is present
  -h, --help              Show this help message

Environment variables:
  FLEET_REPO              Default for --repo
  FLEET_VERSION           Default for --version
  FLEET_INSTALL_DIR       Default for --install-dir
  FLEET_BIN_DIR           Default for --bin-dir
  FLEET_RELEASE_BASE_URL  Override download base URL (for mirrors or testing)
EOF
}

cleanup() {
	if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
		rm -rf "$TMP_DIR"
	fi
}
trap cleanup EXIT INT TERM

die() {
	printf 'error: %s\n' "$1" >&2
	exit 1
}

require_cmd() {
	command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

while [ "$#" -gt 0 ]; do
	case "$1" in
	--repo)
		[ "$#" -ge 2 ] || die "--repo requires a value"
		REPO="$2"
		shift 2
		;;
	--repo=*)
		REPO="${1#--repo=}"
		shift
		;;
	--version)
		[ "$#" -ge 2 ] || die "--version requires a value"
		VERSION="$2"
		shift 2
		;;
	--version=*)
		VERSION="${1#--version=}"
		shift
		;;
	--install-dir)
		[ "$#" -ge 2 ] || die "--install-dir requires a value"
		INSTALL_DIR="$2"
		shift 2
		;;
	--install-dir=*)
		INSTALL_DIR="${1#--install-dir=}"
		shift
		;;
	--bin-dir)
		[ "$#" -ge 2 ] || die "--bin-dir requires a value"
		BIN_DIR="$2"
		shift 2
		;;
	--bin-dir=*)
		BIN_DIR="${1#--bin-dir=}"
		shift
		;;
	--from-source)
		FROM_SOURCE=1
		shift
		;;
	--no-sudo)
		NO_SUDO=1
		shift
		;;
	--allow-unverified)
		ALLOW_UNVERIFIED=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		die "unknown option: $1 (run with --help for usage)"
		;;
	esac
done

case "$REPO" in
*/*) ;;
*) die "invalid --repo $REPO (expected OWNER/REPO)" ;;
esac

detect_platform() {
	uname_s=$(uname -s)
	case "$uname_s" in
	Darwin)
		OS="darwin"
		ROOT_GROUP="wheel"
		;;
	Linux)
		OS="linux"
		ROOT_GROUP="root"
		;;
	*)
		die "unsupported operating system: $uname_s (expected Darwin or Linux)"
		;;
	esac

	uname_m=$(uname -m)
	case "$uname_m" in
	arm64 | aarch64)
		ARCH="arm64"
		;;
	x86_64 | amd64)
		ARCH="amd64"
		;;
	*)
		die "unsupported architecture: $uname_m (expected arm64 or amd64)"
		;;
	esac

	ASSET="fleet-${OS}-${ARCH}"
}

resolve_bin_dir() {
	if [ -n "$BIN_DIR" ]; then
		return 0
	fi
	if [ "$OS" = "darwin" ] && [ -d /opt/homebrew/bin ]; then
		BIN_DIR="/opt/homebrew/bin"
	else
		BIN_DIR="/usr/local/bin"
	fi
}

compute_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print tolower($1)}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print tolower($1)}'
	else
		die "sha256sum or shasum is required to verify download checksum"
	fi
}

extract_sha_from_sums() {
	awk -v asset="$2" '
		NF >= 2 {
			file = $2
			sub(/^\*/, "", file)
			sub(/^\.\//, "", file)
			if (file == asset && $1 ~ /^[0-9A-Fa-f]{64}$/) {
				print tolower($1)
				exit 0
			}
		}
	' "$1"
}

extract_sha_from_manifest() {
	manifest_file="$1"
	asset="$2"
	if command -v jq >/dev/null 2>&1; then
		jq -r --arg f "$asset" '.artifacts[]? | select(.file == $f) | .sha256 // empty' "$manifest_file" | head -n 1 | tr '[:upper:]' '[:lower:]'
		return 0
	fi
	if command -v python3 >/dev/null 2>&1; then
		python3 -c '
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as fh:
    data = json.load(fh)
artifacts = data.get("artifacts") or {}
for item in artifacts.values():
    if isinstance(item, dict) and item.get("file") == sys.argv[2]:
        print(str(item.get("sha256", "")).lower())
        break
' "$manifest_file" "$asset"
		return 0
	fi
	tr '{' '\n' <"$manifest_file" | tr '}' '\n' | awk -v asset="$asset" '
		$0 ~ ("\"file\"[[:space:]]*:[[:space:]]*\"" asset "\"") {
			if (match($0, /"sha256"[[:space:]]*:[[:space:]]*"[0-9A-Fa-f]{64}"/)) {
				seg = substr($0, RSTART, RLENGTH)
				sub(/^.*"sha256"[[:space:]]*:[[:space:]]*"/, "", seg)
				sub(/"$/, "", seg)
				print tolower(seg)
				exit 0
			}
		}
	'
}

download_via_curl() {
	url_base="$1"
	curl -fsSL -o "${TMP_DIR}/${ASSET}" "${url_base}/${ASSET}" || return 1
	if curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${url_base}/SHA256SUMS" 2>/dev/null; then
		return 0
	fi
	rm -f "${TMP_DIR}/SHA256SUMS"
	if curl -fsSL -o "${TMP_DIR}/manifest.json" "${url_base}/manifest.json" 2>/dev/null; then
		return 0
	fi
	rm -f "${TMP_DIR}/manifest.json"
	return 0
}

download_via_gh() {
	require_cmd gh
	if [ "$VERSION" = "latest" ]; then
		gh release download --repo "$REPO" --pattern "$ASSET" --dir "$TMP_DIR" || return 1
		if gh release download --repo "$REPO" --pattern "SHA256SUMS" --dir "$TMP_DIR" 2>/dev/null; then
			return 0
		fi
		rm -f "${TMP_DIR}/SHA256SUMS"
		if gh release download --repo "$REPO" --pattern "manifest.json" --dir "$TMP_DIR" 2>/dev/null; then
			return 0
		fi
		rm -f "${TMP_DIR}/manifest.json"
	else
		gh release download "$VERSION" --repo "$REPO" --pattern "$ASSET" --dir "$TMP_DIR" || return 1
		if gh release download "$VERSION" --repo "$REPO" --pattern "SHA256SUMS" --dir "$TMP_DIR" 2>/dev/null; then
			return 0
		fi
		rm -f "${TMP_DIR}/SHA256SUMS"
		if gh release download "$VERSION" --repo "$REPO" --pattern "manifest.json" --dir "$TMP_DIR" 2>/dev/null; then
			return 0
		fi
		rm -f "${TMP_DIR}/manifest.json"
	fi
	return 0
}

fetch_and_verify_release() {
	if [ -n "$BASE_URL" ]; then
		require_cmd curl
		url_base="${BASE_URL%/}"
		download_via_curl "$url_base" || die "failed to download ${ASSET} from ${url_base}"
	elif [ "$REPO" != "bdatdo0601/fleet" ] && command -v gh >/dev/null 2>&1; then
		download_via_gh || die "failed to download ${ASSET} from ${REPO} via gh"
	else
		require_cmd curl
		if [ "$VERSION" = "latest" ]; then
			gh_base="https://github.com/${REPO}/releases/latest/download"
		else
			gh_base="https://github.com/${REPO}/releases/download/${VERSION}"
		fi
		if ! download_via_curl "$gh_base"; then
			if command -v gh >/dev/null 2>&1; then
				download_via_gh || die "failed to download ${ASSET} from ${REPO}"
			else
				die "failed to download ${ASSET} from ${gh_base} (for private repos, install gh and run gh auth login)"
			fi
		fi
	fi

	SRC_BIN="${TMP_DIR}/${ASSET}"
	[ -s "$SRC_BIN" ] || die "downloaded binary ${ASSET} is empty"

	expected_sha=""
	checksum_source=""
	if [ -s "${TMP_DIR}/SHA256SUMS" ]; then
		expected_sha=$(extract_sha_from_sums "${TMP_DIR}/SHA256SUMS" "$ASSET")
		checksum_source="SHA256SUMS"
	elif [ -s "${TMP_DIR}/manifest.json" ]; then
		expected_sha=$(extract_sha_from_manifest "${TMP_DIR}/manifest.json" "$ASSET")
		checksum_source="manifest.json"
	fi

	if [ -z "$expected_sha" ]; then
		if [ "$ALLOW_UNVERIFIED" -eq 1 ]; then
			printf 'warning: no checksum found for %s; continuing due to --allow-unverified\n' "$ASSET" >&2
			return 0
		fi
		die "no SHA-256 checksum found for ${ASSET} (pass --allow-unverified to bypass)"
	fi

	actual_sha=$(compute_sha256 "$SRC_BIN")
	if [ "$actual_sha" != "$expected_sha" ]; then
		die "SHA-256 mismatch for ${ASSET} (${checksum_source}): got ${actual_sha}, want ${expected_sha}"
	fi
	printf '==> verified %s (%s)\n' "$ASSET" "$checksum_source"
}

build_from_source() {
	require_cmd make
	require_cmd go
	require_cmd npm
	if [ -f "cmd/fleet/main.go" ] && [ -f "Makefile" ]; then
		printf '==> building fleet from local checkout\n'
		make build
		SRC_BIN="./fleet"
	else
		require_cmd git
		printf '==> cloning %s and building from source\n' "$REPO"
		if [ "$VERSION" = "latest" ]; then
			git clone --depth 1 "https://github.com/${REPO}.git" "${TMP_DIR}/src"
		else
			git clone --depth 1 --branch "$VERSION" "https://github.com/${REPO}.git" "${TMP_DIR}/src"
		fi
		(cd "${TMP_DIR}/src" && make build)
		SRC_BIN="${TMP_DIR}/src/fleet"
	fi
	[ -x "$SRC_BIN" ] || die "source build did not produce ${SRC_BIN}"
}

run_install_cmd() {
	if [ "$NO_SUDO" -eq 1 ] || [ "$(id -u)" -eq 0 ]; then
		"$@"
	else
		sudo "$@"
	fi
}

run_bin_cmd() {
	if [ "$NO_SUDO" -eq 1 ] || [ "$(id -u)" -eq 0 ] || { [ -d "$BIN_DIR" ] && [ -w "$BIN_DIR" ]; }; then
		"$@"
	else
		sudo "$@"
	fi
}

install_binary() {
	chmod 755 "$SRC_BIN"
	"$SRC_BIN" version >/dev/null || die "installed binary failed smoke test: ${SRC_BIN} version"

	target="${INSTALL_DIR}/fleet"
	stage="${INSTALL_DIR}/fleet.new.$$"
	link_path="${BIN_DIR}/fleet"

	run_install_cmd mkdir -p "$INSTALL_DIR"
	if [ "$NO_SUDO" -eq 0 ]; then
		run_install_cmd install -m 755 -o root -g "$ROOT_GROUP" "$SRC_BIN" "$stage"
	else
		install -m 755 "$SRC_BIN" "$stage"
	fi
	run_install_cmd mv -f "$stage" "$target"

	run_bin_cmd mkdir -p "$BIN_DIR"
	run_bin_cmd ln -sf "$target" "$link_path"

	installed_ver=$("$target" version 2>/dev/null || true)
	printf 'Installed %s (%s)\n' "$target" "${installed_ver:-unknown}"
	printf 'Symlinked %s -> %s\n' "$link_path" "$target"
	printf '\nNext:\n'
	printf '  Lighthouse (once): fleet init --host <dns-name>\n'
	printf '  New Mac:           fleet join <device-name>\n'
}

detect_platform
resolve_bin_dir
TMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/fleet-install.XXXXXX")

if [ "$FROM_SOURCE" -eq 1 ]; then
	build_from_source
else
	fetch_and_verify_release
fi

install_binary
