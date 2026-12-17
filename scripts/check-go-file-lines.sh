#!/bin/sh
set -eu

MAX_LINES=800
SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH='' cd -- "$SCRIPT_DIR/.." && pwd)
BASELINE_FILE="$SCRIPT_DIR/go-file-lines-baseline.txt"

usage() {
	printf 'Usage: %s [--update-baseline]\n' "$0"
}

update_baseline=0
for arg in "$@"; do
	case "$arg" in
	--update-baseline)
		update_baseline=1
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		printf 'Unknown option: %s\n' "$arg" >&2
		usage >&2
		exit 2
		;;
	esac
done

cd "$REPO_ROOT"

tmp_counts=$(mktemp "${TMPDIR:-/tmp}/go-file-lines.XXXXXX")
tmp_base=""
cleanup() {
	rm -f "$tmp_counts"
	if [ -n "$tmp_base" ]; then
		rm -f "$tmp_base"
	fi
}
trap cleanup EXIT INT TERM

find . \( -name .git -o -name .claude -o -name node_modules \) -prune -o -type f -name '*.go' ! -name '*_test.go' -print |
	LC_ALL=C sort |
	while IFS= read -r path; do
		rel=${path#./}
		lines=$(wc -l <"$path")
		lines=$((lines + 0))
		printf '%d %s\n' "$lines" "$rel"
	done >"$tmp_counts"

if [ "$update_baseline" -eq 1 ]; then
	tmp_base=$(mktemp "$BASELINE_FILE.XXXXXX")
	awk -v max="$MAX_LINES" '$1 > max { print }' "$tmp_counts" >"$tmp_base"
	chmod 0644 "$tmp_base"
	mv "$tmp_base" "$BASELINE_FILE"
	tmp_base=""
	count=$(wc -l <"$BASELINE_FILE")
	count=$((count + 0))
	printf 'Updated %s (%d files exceeding %d lines).\n' "scripts/go-file-lines-baseline.txt" "$count" "$MAX_LINES"
	exit 0
fi

if [ ! -f "$BASELINE_FILE" ]; then
	printf 'Missing baseline file: %s\n' "scripts/go-file-lines-baseline.txt" >&2
	printf 'Run %s --update-baseline to generate it.\n' "$0" >&2
	exit 1
fi

awk -v max="$MAX_LINES" '
FILENAME == ARGV[1] {
	if ($0 ~ /^[[:space:]]*(#|$)/) next
	limit = $1 + 0
	sub(/^[[:space:]]*[0-9]+[[:space:]]+/, "")
	baseline[$0] = limit
	next
}
{
	lines = $1 + 0
	sub(/^[0-9]+ /, "")
	path = $0
	if (path in baseline) {
		if (lines > baseline[path]) {
			printf "%s: %d lines exceeds baseline %d (grandfathered files may not grow)\n", path, lines, baseline[path]
			fail = 1
		}
	} else if (lines > max) {
		printf "%s: %d lines exceeds max %d\n", path, lines, max
		fail = 1
	}
}
END {
	if (fail) {
		print "Go non-test file-size check failed. Split oversized files or shrink below baseline."
		exit 1
	}
}
' "$BASELINE_FILE" "$tmp_counts" >&2
