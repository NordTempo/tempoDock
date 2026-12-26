#!/bin/sh
# Checks scripts/ci/numbering.sh on a throwaway repository: main takes
# migration 0002 and protocol 2; branches off the base commit
# take numbers and expect the check to pass, or fail with its message.
# Run by `make lint` and make check.
set -eu

script=$(cd "$(dirname "$0")" && pwd)/numbering.sh
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"
git init -q -b main
git config user.email ci@example.com
git config user.name ci

mkdir -p internal/store/migrations docs/decisions internal/node/remote
row() { # a numbered record's id is its number, a dated one's its name
	case $1 in [0-9][0-9][0-9][0-9]-[0-9][0-9]-*) id=${1%.md} ;; *) id=$(printf '%s' "$1" | cut -c1-4) ;; esac
	printf '| [%s](%s) | T | accepted |\n' "$id" "$1"
}
readme() { # the index, with a row for each record named
	printf '| # | Decision | Status |\n|---|---|---|\n' >docs/decisions/README.md
	for f in "$@"; do row "$f" >>docs/decisions/README.md; done
}
protocol() { # PROTOCOL [NAME=N...]
	{
		printf 'package remote\n\nconst (\n\tProtocol = %s\n' "$1"
		shift
		for c in "$@"; do printf '\t%s = %s\n' "${c%=*}" "${c#*=}"; done
		printf ')\n'
	} >internal/node/remote/protocol.go
}
echo a >internal/store/migrations/0001_a.sql
echo a >docs/decisions/0001-a.md
readme 0001-a.md
protocol 1
git add -A && git commit -q -m base
echo main >internal/store/migrations/0002_main.sql
echo main >docs/decisions/2026-12-06-main.md
readme 0001-a.md 2026-12-06-main.md
protocol 2 MainProtocol=2
git add -A && git commit -q -m "main's"
git branch -q main-tip

failures=0
# expect pass|fail NAME [MESSAGE]: commits what the caller wrote on a
# branch off the base commit, checks it against main-tip and, for a
# failure, that the output has MESSAGE.
expect() {
	git add -A && git commit -q -m "$2"
	if out=$("$script" main-tip 2>&1); then got=pass; else got=fail; fi
	if [ "$got" != "$1" ]; then
		echo "FAIL: $2: $got, want $1: $out" >&2
		failures=$((failures + 1))
	elif [ -n "${3:-}" ] && ! printf '%s\n' "$out" | grep -qF "$3"; then
		echo "FAIL: $2: no \"$3\" in: $out" >&2
		failures=$((failures + 1))
	fi
	git checkout -q main
}
branch() {
	git checkout -q -B "b$1" main-tip^1
}

branch 1
echo mine >internal/store/migrations/0002_mine.sql
expect fail "main took the migration's number" \
	"migration 0002_mine.sql: 0002 also exists on main as 0002_main.sql: run scripts/dev/renumber"

branch 2
echo mine >docs/decisions/0002-mine.md
readme 0001-a.md 0002-mine.md
expect fail "a new ADR named by number" \
	"ADR 0002-mine.md: name a new record by today's date and a lowercase slug"

branch 3
echo mine >internal/store/migrations/0003_mine.sql
echo mine >docs/decisions/2026-12-06-mine.md
readme 0001-a.md 2026-12-06-mine.md
protocol 3 MineProtocol=3
expect pass "numbers past main's, an ADR named by date"

branch 4
echo mine >internal/store/migrations/0004_mine.sql
expect fail "a gap after main's migrations" "this change's migrations run from 0003 without gaps"

branch 5
echo mine >docs/decisions/2026-12-06-mine.md
expect fail "an ADR without its index row" "docs/decisions/README.md has no row for 2026-12-06-mine.md: run make generate"

branch 6
protocol 2 MineProtocol=2
expect fail "main took the protocol" "MineProtocol = 2, but main has protocol 2 already: run scripts/dev/renumber"

branch 9
protocol 2 MineProtocol=3
expect fail "a new constant past the advertised protocol" "MineProtocol = 3, but Protocol is 2: set Protocol = 3"

branch 10
protocol 3 OldProtocol=1
expect fail "a new constant a rebase left behind" "OldProtocol = 1, but main has protocol 1 already"

branch 11
git rm -q docs/decisions/README.md
expect fail "the index deleted" "docs/decisions/README.md is missing"

if "$script" no-such-rev >/dev/null 2>&1; then
	echo "FAIL: a base that isn't a commit: pass, want fail" >&2
	failures=$((failures + 1))
fi

branch 12
protocol 2
printf 'const TypedProtocol int = 2\n' >>internal/node/remote/protocol.go
expect fail "a typed constant main has" "TypedProtocol = 2, but main has protocol 2 already"

branch 13
mkdir -p internal/store/migrations/examples
echo x >internal/store/migrations/examples/0002_main.sql
expect pass "a nested file isn't a migration"

branch 7
protocol 4
expect fail "the protocol moved twice" "this change sets Protocol = 4, but main's is 2: a change moves it once, to 3"

# In CI the checkout is the merge commit and the base its first parent:
# both migrations 0002 are in the tree.
branch 8
echo mine >internal/store/migrations/0002_mine.sql
git add -A && git commit -q -m mine
git checkout -q -B merged main-tip
git merge -q --no-edit b8
if out=$("$script" HEAD^1 2>&1); then
	echo "FAIL: a merge commit with two migrations 0002: pass, want fail" >&2
	failures=$((failures + 1))
elif ! printf '%s\n' "$out" | grep -qF "0002 also exists on main as 0002_main.sql"; then
	echo "FAIL: a merge commit with two migrations 0002: $out" >&2
	failures=$((failures + 1))
fi

# A push fetches the commit before it: a full clone keeps all its history,
# and CI's shallow checkout, which lacks that commit, gets only that one.
git checkout -q main
before=$(git rev-parse HEAD)
git commit -q --allow-empty -m pushed
push() { # COMMITS [CLONE OPTION]: how many commits the clone has up to BEFORE
	clone=$repo/clone$1
	git clone -q ${2:-} "file://$repo" "$clone"
	if ! out=$(cd "$clone" && GITHUB_EVENT_NAME=push BEFORE=$before "$script" 2>&1); then
		echo "FAIL: a push in a clone ${2:-}: $out" >&2
		failures=$((failures + 1))
	elif got=$(git -C "$clone" rev-list --count "$before") && [ "$got" != "$1" ]; then
		echo "FAIL: a push in a clone ${2:-}: $got commits up to BEFORE, want $1" >&2
		failures=$((failures + 1))
	fi
}
push 2
push 1 --depth=1

[ "$failures" -eq 0 ] && echo "numbering_test: ok"
exit "$failures"
