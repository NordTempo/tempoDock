#!/usr/bin/env bash
# Runs the integration tests (make test-integration, CI's integration job):
# the tests in files built with the integration tag, which need Docker,
# Caddy or BuildKit. Unit tests are make test's.
#
#   scripts/integration-tests.sh          # run them
#   scripts/integration-tests.sh --list   # print PACKAGE TEST lines
#
# internal/node/probe runs whole: its tests skip themselves until make
# probe has built the programs they start, which make test-integration
# does and make test doesn't.
set -euo pipefail
cd "$(dirname "$0")/.."

# tests prints "./dir TestName" for every integration test. TestMain runs
# with its package whatever -run says.
tests() {
	git ls-files -co --exclude-standard '*_test.go' ':!cmd/dock-analytics' ':!cmd/dock-caddy' ':!third_party' | while IFS= read -r file; do
		constraint=$(grep -m1 '^//go:build ' "$file") || continue
		[[ $constraint =~ (^|[^!A-Za-z0-9_])integration($|[^A-Za-z0-9_]) ]] || continue
		sed -nE "/^func TestMain\(/d; s|^func (Test[A-Za-z0-9_]+)\(.*|./$(dirname "$file") \1|p" "$file"
	done | LC_ALL=C sort -u
}

all=$(tests)
if [ -z "$all" ]; then
	echo "integration-tests: found no integration tests" >&2
	exit 1
fi
if [ "${1:-}" = --list ]; then
	printf '%s\n' "$all"
	exit 0
fi
packages=()
while IFS= read -r package; do packages+=("$package"); done < <(cut -d' ' -f1 <<<"$all" | LC_ALL=C sort -u)
names=$(cut -d' ' -f2 <<<"$all" | LC_ALL=C sort -u | paste -sd'|')
echo "integration-tests: $(wc -l <<<"$all") tests in ${#packages[@]} packages"

status=0
go test -tags integration -count=1 ./internal/node/probe || status=1
go test -tags integration -count=1 -timeout 15m -run "^($names)\$" "${packages[@]}" || status=1
exit $status
