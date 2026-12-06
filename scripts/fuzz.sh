#!/usr/bin/env bash
#
# Run every Go fuzz target for a fixed time each.
#
#   scripts/fuzz.sh                    every target in FUZZPKGS, FUZZTIME each
#   FUZZTIME=5m scripts/fuzz.sh        longer budget per target
#   FUZZPKGS=./wallet scripts/fuzz.sh  only one package
#   FUZZRUN='^FuzzParseAmount$' scripts/fuzz.sh   only targets matching a regex
#
# `go test -fuzz` accepts exactly one target per invocation, so the targets are
# enumerated with `go test -list` rather than hard-coded: a fuzz function added
# to core or wallet is picked up the next night without anyone editing this
# file. Each target is anchored (-fuzz=^Name$) because the regex is a prefix
# match otherwise, and FuzzSelectProducesAnApplicableBlock would also select
# anything that merely starts with that name.
#
# A failure leaves the crashing input under <pkg>/testdata/fuzz/<Target>/. That
# file is the regression test: commit it next to the fix and the ordinary
# `go test` run replays it forever after. The script keeps going after a
# failing target so one crasher does not hide another, and exits non-zero at
# the end if any target failed.
set -euo pipefail

cd "$(dirname "$0")/.."

GO=${GO:-go}
FUZZTIME=${FUZZTIME:-30s}
FUZZPKGS=${FUZZPKGS:-./core ./wallet}
FUZZRUN=${FUZZRUN:-.}
# Per-target go test timeout: the fuzz budget plus room to build and to run the
# seed corpus first (the core oracle targets mine blocks while seeding).
FUZZTIMEOUT=${FUZZTIMEOUT:-}

failed=()
ran=0
for pkg in $FUZZPKGS; do
	targets=$("$GO" test -list '^Fuzz' "$pkg" | grep '^Fuzz' | grep -E -- "$FUZZRUN" || true)
	if [ -z "$targets" ]; then
		echo "== $pkg: no fuzz targets match '$FUZZRUN'"
		continue
	fi
	for t in $targets; do
		echo "== $pkg $t (fuzztime $FUZZTIME)"
		args=(test "$pkg" -run '^$' -fuzz "^${t}\$" -fuzztime "$FUZZTIME")
		if [ -n "$FUZZTIMEOUT" ]; then
			args+=(-timeout "$FUZZTIMEOUT")
		fi
		ran=$((ran + 1))
		if ! "$GO" "${args[@]}"; then
			failed+=("$pkg $t")
		fi
	done
done

echo
echo "fuzzed $ran target(s), ${#failed[@]} failed"
if [ "${#failed[@]}" -gt 0 ]; then
	printf '  FAILED: %s\n' "${failed[@]}"
	echo "crashing inputs are under <pkg>/testdata/fuzz/<Target>/ — commit them with the fix"
	exit 1
fi
