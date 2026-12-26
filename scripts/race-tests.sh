#!/usr/bin/env bash
# Runs the race detector on the most concurrent packages (make test-race,
# CI's race job): every test of internal/core, internal/api and
# internal/mcp, and of the packages under them.
#
#   scripts/race-tests.sh -race [other build flags of go test]
#
# internal/core's tests run as four processes side by side, each with a
# quarter of them. SQLite's allocator has one lock per process, so one
# process keeps only two of a CI runner's four cores busy.
set -euo pipefail
cd "$(dirname "$0")/.."

processes=4
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

go test "$@" -c -o "$dir/core.test" ./internal/core
(cd internal/core && "$dir/core.test" -test.list .) | grep -E '^(Test|Example|Fuzz)' >"$dir/tests"
echo "race-tests: internal/core's $(wc -l <"$dir/tests" | tr -d ' ') tests in $processes processes"

go list ./internal/core/... ./internal/api/... ./internal/mcp/... | grep -v '/internal/core$' >"$dir/packages"
others=()
while IFS= read -r package; do others+=("$package"); done <"$dir/packages"
go test "$@" -timeout 30m "${others[@]}" >"$dir/others.out" 2>&1 &
pids=($!)
outputs=("$dir/others.out")
for ((i = 0; i < processes; i++)); do
	names=$(awk -v n=$processes -v i=$i 'NR % n == i' "$dir/tests" | paste -sd'|' -)
	(cd internal/core && "$dir/core.test" -test.paniconexit0 -test.parallel 2 -test.timeout 30m -test.run "^($names)\$") >"$dir/core$i.out" 2>&1 &
	pids+=($!)
	outputs+=("$dir/core$i.out")
done

status=0
for i in "${!pids[@]}"; do
	result=ok
	wait "${pids[$i]}" || result=FAIL status=1
	echo "== $(basename "${outputs[$i]}" .out): $result"
	cat "${outputs[$i]}"
done
exit $status
