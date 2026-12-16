#!/bin/sh
# Counts the lines a change adds to hand-written files and fails a pull
# request over the limit, unless its description has a `## Why one PR`
# section. Generated files (linguist-generated in .gitattributes), tests
# and e2e/ don't count. One PR is one behavior you could revert alone:
# a change over the limit is usually several, and lands better as a
# stack. New code in its own directory, a mechanical sweep or a docs
# rewrite can be one PR; the section says which.
#
# A pull request's checkout is its merge commit, whose first parent is
# the base branch. Outside a pull request it only reports.
#
#   scripts/ci/pr-size.sh                 # in CI, with PR_BODY set
#   scripts/ci/pr-size.sh origin/main     # locally, against a base
set -eu

limit=1500

base=${1:-}
if [ -z "$base" ]; then
	case "${GITHUB_EVENT_NAME:-}" in
	pull_request) base=HEAD^1 ;;
	*) echo "pr-size: pass the base revision" >&2; exit 2 ;;
	esac
fi
cd "$(git rev-parse --show-toplevel)"
base=$(git merge-base "$base" HEAD)

# Added lines per file against the working tree, which is HEAD in CI;
# locally (make check) that takes in uncommitted and untracked files.
# A binary file counts as nothing: numstat prints "-" for it, and grep -I
# finds no line in an untracked one.
list="${TMPDIR:-/tmp}/pr-size.$$"
trap 'rm -f "$list" "$list.raw" "$list.attr" "$list.gen"' EXIT
git -c core.quotePath=false diff --numstat --no-renames "$base" -- >"$list.raw"
cut -f1,3 "$list.raw" >"$list"
git -c core.quotePath=false ls-files --others --exclude-standard >"$list.raw"
while IFS= read -r path; do
	if [ -f "$path" ]; then
		printf '%s\t%s\n' "$(grep -cI '' "$path" || true)" "$path"
	fi
done <"$list.raw" >>"$list"
# Generated means marked so in the base, so a pull request can't exempt
# its own files. Git before 2.40 reads the working tree's marks instead.
set --
if git check-attr --source="$base" linguist-generated -- . >/dev/null 2>&1; then
	set -- --source="$base"
fi
cut -f2 "$list" | git -c core.quotePath=false check-attr "$@" --stdin linguist-generated >"$list.attr"
sed -n -e 's/: linguist-generated: set$//p' -e 's/: linguist-generated: true$//p' "$list.attr" >"$list.gen"

added=$(awk -F'\t' '
	FILENAME == ARGV[1] { generated[$0] = 1; next }
	$1 == "-" || ($2 in generated) { next }
	$2 ~ /_test\.(go|sh)$|\.test\.tsx?$|(^|\/)testdata\/|^e2e\// { next }
	{ sum += $1 }
	END { print sum + 0 }
' "$list.gen" "$list")

echo "pr size: $added lines added to hand-written files (limit $limit)"
[ "$added" -le "$limit" ] && exit 0

why="Split it into a stack of PRs, each one behavior that lands and reverts alone (a refactor first, then the feature, then the UI). If one PR really is right (new code in its own directory, a mechanical sweep, a docs rewrite), add a '## Why one PR' section to the description saying so."
if [ "${GITHUB_EVENT_NAME:-}" != pull_request ]; then
	echo "pr-size: over the limit. $why"
	exit 0
fi
if printf '%s\n' "${PR_BODY:-}" | grep -q '^## Why one PR'; then
	echo "pr-size: over the limit; the description says why it is one PR."
	exit 0
fi
echo "::error::$added lines added to hand-written files, over the limit of $limit. $why"
exit 1
