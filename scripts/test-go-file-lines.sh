#!/bin/sh
set -eu

fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
mkdir "$fixture/scripts"
cp scripts/check-go-file-lines.sh "$fixture/scripts/"
cd "$fixture"

check=scripts/check-go-file-lines.sh
awk 'BEGIN { for (i = 0; i < 1000; i++) print "// line" }' >sample.go
cp sample.go sample_test.go
echo "// extra" >>sample_test.go
"$check"

# Count the final line even if it has no newline, and report every violation.
printf '// extra' >>sample.go
cp sample.go "other file.go"
if "$check" 2>error.log; then
	echo "Expected the file size check to reject 1001 lines" >&2
	exit 1
fi
for file in sample.go "other file.go"; do
	grep -Fq "$file:1001: non-test Go files must not exceed 1000 lines" error.log || {
		cat error.log >&2
		exit 1
	}
done
