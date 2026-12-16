#!/bin/sh
# Checks scripts/ci/pr-size.sh on a throwaway repository: each case
# commits files over a base commit and expects the check to pass or fail
# as a pull request would. Run by `make lint` and CI's lint job.
set -eu

script=$(cd "$(dirname "$0")" && pwd)/pr-size.sh
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"
git init -q -b main
git config user.email ci@example.com
git config user.name ci
printf 'gen.json linguist-generated\ngen2.json linguist-generated=true\n' >.gitattributes
seq 2000 >old.go
git add .gitattributes old.go
git commit -q -m base

failures=0
# lines N PATH: writes N lines to PATH.
lines() {
	mkdir -p "$(dirname "$2")"
	seq "$1" >"$2"
}
# expect pass|fail NAME [BODY]: commits what the caller wrote, runs the
# check as a pull request with BODY as its description, and resets to
# base.
expect() {
	git add -A
	git commit -q -m "$2"
	if GITHUB_EVENT_NAME=pull_request PR_BODY=${3:-} "$script" >/dev/null 2>&1; then got=pass; else got=fail; fi
	if [ "$got" != "$1" ]; then
		echo "FAIL: $2: $got, want $1" >&2
		failures=$((failures + 1))
	fi
	git reset -q --hard HEAD^1
}

lines 1500 main.go && expect pass "1500 lines, at the limit"
lines 1501 main.go && expect fail "1501 lines, over the limit"
lines 900 a.go && lines 900 web/b.tsx && expect fail "over the limit across files"
lines 1501 main.go && expect pass "over the limit with a reason" "Adds X.

## Why one PR

A new directory."
lines 1501 main.go && expect fail "a reason in passing isn't a section" "Why one PR: it is big"
lines 5000 gen.json && expect pass "a generated file"
lines 5000 gen2.json && expect pass "a generated file marked =true"
if git check-attr --source=HEAD linguist-generated -- . >/dev/null 2>&1; then
	printf 'big.json linguist-generated\n' >>.gitattributes && lines 5000 big.json && expect fail "a file the PR itself marks generated"
fi
lines 5000 a_test.sh && expect pass "a shell test"
lines 5000 main_test.go && lines 5000 web/a.test.ts && lines 5000 web/b.unit.test.tsx && expect pass "tests"
lines 5000 internal/x/testdata/big.txt && lines 5000 e2e/apps/a/index.js && expect pass "test data and e2e"

lines 1501 main.go
git add main.go && git commit -q -m big
if ! GITHUB_EVENT_NAME= "$script" HEAD^1 >/dev/null 2>&1; then
	echo "FAIL: outside a pull request it only reports" >&2
	failures=$((failures + 1))
fi
git reset -q --hard HEAD^1

if GITHUB_EVENT_NAME=pull_request "$script" no-such-rev >/dev/null 2>&1; then
	echo "FAIL: a base git can't read fails the check" >&2
	failures=$((failures + 1))
fi

git checkout -q -b feature
lines 10 f.go && git add f.go && git commit -q -m feature
git checkout -q main && git rm -q old.go && git commit -q -m "main moves on"
git checkout -q feature
if [ "$(GITHUB_EVENT_NAME= "$script" main)" != "pr size: 10 lines added to hand-written files (limit 1500)" ]; then
	echo "FAIL: main's newer commits don't count against the branch" >&2
	failures=$((failures + 1))
fi
git checkout -q main && git reset -q --hard HEAD^1 && git branch -q -D feature

{ printf '\000'; seq 5000; } >tool
if [ "$(GITHUB_EVENT_NAME= "$script" HEAD)" != "pr size: 0 lines added to hand-written files (limit 1500)" ]; then
	echo "FAIL: an untracked binary file counts as nothing" >&2
	failures=$((failures + 1))
fi

[ "$failures" -eq 0 ] && echo "pr-size_test: ok"
exit "$failures"
