#!/bin/sh
# Check each INVARIANT/PROPERTY of every config on its own (TypeOK stays on), so a failing
# config still reports a verdict for its other properties. Output: results/per-property.txt.
#
#   EVERYSTATE=/path/to/everystate ./run-per-property.sh
set -u
cd "$(dirname "$0")" || exit 1
ES=${EVERYSTATE:-everystate}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p results
: >results/per-property.txt

for cfg in ./*.cfg; do
	base=$(basename "$cfg" .cfg)
	spec=${base%%_*}
	grep -E '^(INVARIANT|PROPERTY) ' "$cfg" | grep -v 'TypeOK' | while read -r kw prop; do
		one="$tmp/$base-$prop.cfg"
		grep -v -E '^(INVARIANT|PROPERTY) ' "$cfg" >"$one"
		printf 'INVARIANT TypeOK\n%s %s\n' "$kw" "$prop" >>"$one"
		out=$("$ES" -workers auto -config "$one" "$spec.tla" 2>&1)
		code=$?
		states=$(printf '%s\n' "$out" | grep -E 'states generated' | tail -1 |
			sed -E 's/^Progress\([0-9]+\) at [^:]*:[^:]*:[^:]*: //; s/ states generated, / gen \/ /; s/ distinct states found.*/ distinct/')
		if [ "$code" = 0 ]; then verdict=PASS; else verdict="FAIL(exit $code)"; fi
		printf '%-26s %-24s %-14s %s\n' "$base" "$prop" "$verdict" "$states" | tee -a results/per-property.txt
	done
done
