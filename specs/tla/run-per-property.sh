#!/bin/sh
# Check each INVARIANT/PROPERTY of every config on its own (TypeOK stays on), so a failing
# config still reports a verdict for its other properties. Output: results/per-property.txt.
# Exits non-zero if any property check fails.
#
#   EVERYSTATE=/path/to/everystate ./run-per-property.sh
set -u
cd "$(dirname "$0")" || exit 1
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p results
: >results/per-property.txt

run_checker() {
	cfg_file=$1
	spec_file=$2
	meta_dir=$3
	if [ -n "${EVERYSTATE:-}" ]; then
		"$EVERYSTATE" -workers auto -config "$cfg_file" "$spec_file"
		return $?
	fi
	if command -v everystate >/dev/null 2>&1; then
		everystate -workers auto -config "$cfg_file" "$spec_file"
		return $?
	fi
	tla_jar="${TLC_JAR:-$HOME/.cache/fleet-ci-tools/tla/tla2tools.jar}"
	java_bin=""
	for cand in "${JAVA_HOME:-}/bin/java" /opt/homebrew/opt/openjdk/bin/java /opt/homebrew/opt/openjdk@*/bin/java /usr/local/opt/openjdk/bin/java /usr/local/opt/openjdk@*/bin/java "$(command -v java 2>/dev/null || true)"; do
		if [ -n "$cand" ] && [ -x "$cand" ] && "$cand" -version >/dev/null 2>&1; then
			java_bin=$cand
			break
		fi
	done
	if [ -z "$java_bin" ] || [ ! -f "$tla_jar" ]; then
		echo "error: everystate or java + $tla_jar required" >&2
		return 1
	fi
	mkdir -p "$meta_dir"
	"$java_bin" -XX:+UseParallelGC -cp "$tla_jar" tlc2.TLC -noGenerateSpecTE -workers 2 -metadir "$meta_dir" -config "$cfg_file" "$spec_file"
}

rc=0
for cfg in ./*.cfg; do
	[ -e "$cfg" ] || continue
	base=$(basename "$cfg" .cfg)
	spec=${base%%_*}
	props="$tmp/$base.props"
	grep -E '^(INVARIANT|PROPERTY) ' "$cfg" | grep -v 'TypeOK' >"$props" || true
	while read -r kw prop; do
		[ -n "${kw:-}" ] || continue
		one="$tmp/$base-$prop.cfg"
		grep -v -E '^(INVARIANT|PROPERTY) ' "$cfg" >"$one" || true
		printf 'INVARIANT TypeOK\n%s %s\n' "$kw" "$prop" >>"$one"
		out=$(run_checker "$one" "$spec.tla" "$tmp/meta-$base-$prop" 2>&1)
		code=$?
		states=$(printf '%s\n' "$out" | grep -E 'states generated' | tail -1 |
			sed -E 's/^Progress\([0-9]+\) at [^:]*:[^:]*:[^:]*: //; s/ states generated, / gen \/ /; s/ distinct states found.*/ distinct/' || true)
		if [ "$code" = 0 ]; then
			verdict=PASS
		else
			verdict="FAIL(exit $code)"
			rc=1
		fi
		printf '%-26s %-24s %-14s %s\n' "$base" "$prop" "$verdict" "$states" | tee -a results/per-property.txt
	done <"$props"
done
exit "$rc"
