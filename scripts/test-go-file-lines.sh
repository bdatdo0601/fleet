#!/bin/sh
set -eu

fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
mkdir "$fixture/scripts"
cp scripts/check-go-file-lines.sh "$fixture/scripts/"
cd "$fixture"

check=scripts/check-go-file-lines.sh
baseline=scripts/go-file-lines-baseline.txt
expect_failure() {
	if "$check" 2>error.log; then
		echo "Expected file size check to reject $1" >&2
		exit 1
	fi
	grep -Fq "$1" error.log || { cat error.log >&2; exit 1; }
}

: >"$baseline"
awk 'BEGIN { for (i = 0; i < 800; i++) print "// line" }' >sample.go
cp sample.go sample_test.go
echo "// test" >>sample_test.go
"$check"

echo "// extra" >>sample.go
expect_failure "sample.go: 801 lines exceeds max 800"
"$check" --update-baseline >/dev/null
"$check"
echo "// growth" >>sample.go
expect_failure "sample.go: 802 lines exceeds baseline 801"
