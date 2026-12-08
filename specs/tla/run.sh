#!/bin/sh
# Run every TLC model config in this directory with the everystate model checker
# (TLC-compatible CLI and output; https://github.com/mattzcarey/everystate).
#
#   EVERYSTATE=/path/to/everystate ./run.sh        # or have `everystate` on PATH
#   ./run.sh SessionSync_hooks                     # run one config
#
# Writes TLC-format output to results/<config>.txt and prints one summary line per
# config. Expected verdicts are listed in REPORT.md.
set -u
cd "$(dirname "$0")" || exit 1
ES=${EVERYSTATE:-everystate}
mkdir -p results

if [ "$#" -eq 0 ]; then
	for path in ./*.cfg; do
		[ -e "$path" ] || continue
		cfg=${path#./}
		set -- "$@" "${cfg%.cfg}"
	done
fi
for cfg in "$@"; do
	spec=${cfg%%_*}
	"$ES" -workers auto -config "$cfg.cfg" "$spec.tla" >"results/$cfg.txt" 2>&1
	code=$?
	verdict=$(grep -m1 -E '^Error: (Invariant|Temporal|Action|Deadlock)|is violated|No error has been found' "results/$cfg.txt")
	states=$(grep -E "states generated" "results/$cfg.txt" | tail -1 | sed "s/^Progress([0-9]*) at [^:]*:[^:]*:[^:]*: //")
	printf '%-24s exit=%-3s %s | %s\n' "$cfg" "$code" "${verdict:-?}" "${states:-?}"
done
