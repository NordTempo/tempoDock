#!/usr/bin/env bash
# Succeeds when this push to main holds exactly the files its pull request
# already passed ci with, so ci.yml doesn't run it all again (a branch up
# to date with main squashes to its own tree). changes.sh's output comes on
# stdin: every part it sets must have run there (a stacked pull request's
# ci compares with the branch below it, and can skip parts). A rest it
# skipped (changes.sh) still runs here, on its own: rest=true goes to
# $GITHUB_OUTPUT. Anything it can't tell fails, and ci runs.
#
#   passed-in-pr.sh <changes   # in a checkout; GH_TOKEN, GITHUB_REPOSITORY
set -euo pipefail

[[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_RUN_ATTEMPT:-1} == 1 ]] || exit 1
repo=repos/${GITHUB_REPOSITORY:?}
sha=$(git rev-parse HEAD)
head=$(gh api "$repo/commits/$sha/pulls" --jq "map(select(.merge_commit_sha == \"$sha\"))[0].head.sha // empty")
[[ -n $head ]] || exit 1
[[ $(gh api "$repo/git/commits/$head" --jq .tree.sha) == $(git rev-parse 'HEAD^{tree}') ]] || exit 1
run=$(gh api "$repo/actions/workflows/ci.yml/runs?head_sha=$head&event=pull_request&status=success&per_page=1" --jq '.workflow_runs[0].id // empty')
[[ -n $run ]] || exit 1
passed=$(gh api "$repo/actions/runs/$run/jobs?per_page=100" --jq '.jobs[] | select(.conclusion == "success").name')
rest=false
while IFS='=' read -r part changed; do
	[[ $changed == true ]] || continue
	case $part in
	go) job=test ;;
	dev) job=macos ;;
	store) job=analytics ;;
	rest)
		grep -qx integration-rest <<<"$passed" || rest=true
		continue
		;;
	*) job=$part ;;
	esac
	grep -qx "$job" <<<"$passed" || { echo "$job didn't run in the pull request's ci"; exit 1; }
done
echo "these files passed ci in their pull request: run $run"
echo "rest=$rest" >>"$GITHUB_OUTPUT"
