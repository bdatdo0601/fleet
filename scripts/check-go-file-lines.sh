#!/bin/sh
set -eu

if [ "$#" -ne 0 ]; then
	echo "Usage: $0" >&2
	exit 2
fi

cd "$(dirname "$0")/.."

find . \( -name .git -o -name .claude -o -name node_modules \) -prune -o \
	-type f -name '*.go' ! -name '*_test.go' -exec awk -v max=1000 '
	FNR == max + 1 {
		printf "%s:%d: non-test Go files must not exceed %d lines\n", FILENAME, FNR, max
		fail = 1
	}
	END { if (fail) exit 1 }
' {} + >&2
