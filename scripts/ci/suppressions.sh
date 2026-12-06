#!/usr/bin/env bash
# Counts two things that spread by copying in the Go and TypeScript
# sources, and fails unless each count is exactly its budget:
#
#   - lint suppressions (//nolint, biome-ignore, @ts-ignore and the like);
#   - comments that justify a workaround instead of fixing it ("hack",
#     "workaround", "waits briefly", "give it time to", a TODO without an
#     issue): the next change copies the workaround along with its excuse.
#
# A new one raises its budget in the same PR, with the reason in the PR
# description; removing one lowers it, so the budget never leaves room for
# another to slip in. Run by make lint and CI's lint job. Untracked files
# count too, so make lint sees a change before its commit. third_party
# holds patched copies of dependencies, not our code.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
failed=0

# budgeted WHAT BUDGET PATTERN FIX: fails unless git grep -P finds PATTERN
# on exactly BUDGET lines; FIX says what to do instead.
budgeted() {
	local what=$1 budget=$2 pattern=$3 fix=$4 found count status=0
	# git grep exits 1 for no match and above 1 for an error (a git
	# without PCRE), which must not read as a count of 0.
	found=$(git grep --untracked -nP "$pattern" -- '*.go' '*.ts' '*.tsx' ':!*.gen.ts' ':!*.d.ts' ':!third_party') || status=$?
	if ((status > 1)); then
		echo "::error::git grep -P failed (status $status) counting $what: it needs a git built with PCRE."
		failed=1
		return
	fi
	count=$(grep -c . <<<"$found" || true)
	if ((count > budget)); then
		echo "$found"
		echo "::error::$count $what, over the budget of $budget. $fix"
		failed=1
	elif ((count < budget)); then
		echo "::error::$count $what, under the budget of $budget. Lower it in scripts/ci/suppressions.sh to $count."
		failed=1
	else
		echo "$what: $count (budget $budget)"
	fi
}

budgeted "lint suppressions" 45 \
	'//[[:space:]]*nolint|#nosec|//lint:ignore|biome-ignore|@ts-(ignore|expect-error|nocheck)|eslint-disable' \
	"Fix the code instead; if a suppression really is the right call, raise its budget in scripts/ci/suppressions.sh and say why in the PR."

# In a comment (// that isn't a URL's ://, /*, or a block comment's *):
# the words people use to excuse a workaround, and a TODO, FIXME or XXX
# with no issue (#123) or link on its line.
comment='((^|[^:])//|/\*|^\s*\*)'
budgeted "comments that justify a workaround" 4 \
	"(?i)$comment.*(\\bhack(s|y|ed)?\\b|\\bwork-?arounds?\\b|\\bwork around\\b|\\bkludge|\\bband-?aid\\b|for some reason|(not sure|no idea|don.t know) why|\\b(temporary|temp|quick) fix|\\bseems to (fix|help|work)\\b|\\bmakes? it work\\b|\\bjust in case\\b|\\bshould be enough\\b|\\bto be safe\\b|\\bgives? .{0,30}\\btime to\\b|\\b(has|have) time to\\b|\\b(waits?|sleeps?|delays?|pauses?) (a bit|briefly|a moment|a little)\\b|\\bsleeps? (to let|so that|so the|to give|to make sure)\\b|\\bsleeps?\\b.{0,40}\\bto settle\\b)|$comment\\s*(?-i:TODO|FIXME|XXX)\\b(?!.*(#[0-9]+|https?://))" \
	"Fix the cause in code instead of explaining the workaround: wait for the event itself (a channel, a bus event, a condition polled to a deadline), not for time to pass; make a rule a check or a test; put a TODO in an issue and link it (TODO(#123)). A comment says what code is for and how to call it."

exit "$failed"
