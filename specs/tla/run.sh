#!/bin/sh
# Run TLC model configs in this directory using everystate (if set/on PATH) or Java TLC.
#
#   EVERYSTATE=/path/to/everystate ./run.sh        # use everystate explicitly
#   ./run.sh SessionSync_current                   # run one config
#
# Writes checker output to results/<config>.txt and exits non-zero if any run fails.
set -u
cd "$(dirname "$0")" || exit 1
mkdir -p results

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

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

if [ "$#" -eq 0 ]; then
	for path in ./*.cfg; do
		[ -e "$path" ] || continue
		cfg=${path#./}
		set -- "$@" "${cfg%.cfg}"
	done
fi

rc=0
for cfg in "$@"; do
	spec=${cfg%%_*}
	run_checker "$cfg.cfg" "$spec.tla" "$tmp/meta-$cfg" >"results/$cfg.txt" 2>&1
	code=$?
	if [ "$code" -ne 0 ]; then
		rc=1
	fi
	verdict=$(grep -m1 -E '^Error: (Invariant|Temporal|Action|Deadlock)|is violated|No error has been found' "results/$cfg.txt" || true)
	states=$(grep -E "states generated" "results/$cfg.txt" | tail -1 | sed "s/^Progress([0-9]*) at [^:]*:[^:]*:[^:]*: //" || true)
	printf '%-24s exit=%-3s %s | %s\n' "$cfg" "$code" "${verdict:-?}" "${states:-?}"
done
exit "$rc"
