#!/usr/bin/env bash
# Succeeds when this push to main holds exactly the files its pull request
# already passed ci with, so ci.yml doesn't run it all again (a branch up
# to date with main squashes to its own tree). Anything it can't tell
# fails, and ci runs.
#
#   scripts/ci/passed-in-pr.sh   # in a checkout; GH_TOKEN, GITHUB_REPOSITORY
set -euo pipefail

[[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_RUN_ATTEMPT:-1} == 1 ]] || exit 1
repo=repos/${GITHUB_REPOSITORY:?}
sha=$(git rev-parse HEAD)
head=$(gh api "$repo/commits/$sha/pulls" --jq "map(select(.merge_commit_sha == \"$sha\"))[0].head.sha // empty")
[[ -n $head ]] || exit 1
[[ $(gh api "$repo/git/commits/$head" --jq .tree.sha) == $(git rev-parse 'HEAD^{tree}') ]] || exit 1
run=$(gh api "$repo/actions/workflows/ci.yml/runs?head_sha=$head&event=pull_request&status=success&per_page=1" --jq '.workflow_runs[0].html_url // empty')
[[ -n $run ]] || exit 1
echo "these files passed ci in their pull request: $run"
