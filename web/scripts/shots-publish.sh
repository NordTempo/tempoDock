#!/usr/bin/env bash
# Attaches web/scripts/shots.ts's images (and flow.webm) to a pull request:
# commits them, outside any branch, to refs/shots/pr-<N> on origin and
# comments on the PR with each route's desktop and phone shot side by side.
# Refs outside refs/heads aren't fetched by clones, so the images never
# reach anyone's checkout, and nothing lands in the PR's diff (CI's
# no-binaries check). A later run for the same PR adds a commit on top, so
# older comments keep their images.
#
#   web/scripts/shots-publish.sh <pr> [dir]    # dir: .data/shots
#   NOTE="what changed" web/scripts/shots-publish.sh 123
set -euo pipefail
pr=${1:?usage: shots-publish.sh <pr> [dir]}
dir=${2:-.data/shots}
cd "$(git rev-parse --show-toplevel)"
shopt -s nullglob
files=("$dir"/*.png "$dir"/*.webm)
((${#files[@]})) || { echo "shots-publish: nothing in $dir; run web/scripts/shots.ts first" >&2; exit 1; }

repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)
ref=refs/shots/pr-$pr
tree=$(for f in "${files[@]}"; do
	printf '100644 blob %s\t%s\n' "$(git hash-object -w "$f")" "$(basename "$f")"
done | git mktree)
parent=()
if git fetch -q origin "+$ref:$ref" 2>/dev/null; then parent=(-p "$(git rev-parse "$ref")"); fi
commit=$(git commit-tree "$tree" "${parent[@]}" -m "screenshots for #$pr")
git push -q origin "$commit:$ref"
git update-ref -d "$ref" 2>/dev/null || true

raw=https://raw.githubusercontent.com/$repo/$commit
{
	echo "### Screenshots ($(git rev-parse --short HEAD))"
	if [[ -n ${NOTE:-} ]]; then printf '\n%s\n' "$NOTE"; fi
	for f in "$dir"/*.desktop.png "$dir"/*.phone.png; do
		name=$(basename "$f" .png)
		route=${name%.*}
		# Each route once, its desktop and phone shots side by side.
		[[ $name == *.phone && -f $dir/$route.desktop.png ]] && continue
		printf '\n`%s`\n\n' "$route"
		[[ -f $dir/$route.desktop.png ]] && printf '<img src="%s/%s.desktop.png" width="600"> ' "$raw" "$route"
		[[ -f $dir/$route.phone.png ]] && printf '<img src="%s/%s.phone.png" width="190">' "$raw" "$route"
		echo
	done
	if [[ -f $dir/flow.webm ]]; then
		printf '\nVideo: [flow.webm](%s/flow.webm)\n' "$raw"
	fi
} | gh pr comment "$pr" --body-file -
