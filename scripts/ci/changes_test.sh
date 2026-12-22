#!/bin/sh
# Checks changes.sh's classification. Run by `make lint` and CI's lint job.
#
# First a few paths and the go/web/site/mobile/dev each must set. Then every file Go
# reads that isn't Go itself must count as Go, so a change to it runs the
# Go jobs: what //go:embed embeds, and what tests read by a relative path
# ("../../web/src/routes", filepath.Join("..", "..", "web", ...), or
# filepath.Join(root, "web", "src") with root such a path). A directory a
# test walks counts as any file in it (web/src/any-file). A file found
# here that changes.sh files under web or docs only fails this.
set -eu
dir=$(dirname "$0")
root=$(cd "$dir/../.." && pwd)
cd "$root"
fail=0
classify() {
	printf '%s\n' "$1" | CHANGES_FILES=- GITHUB_OUTPUT=/dev/stdout "$dir/changes.sh" | tr '\n' ' '
}
while read -r file want; do
	got=$(classify "$file")
	if [ "$got" != "$want " ]; then
		echo "changes.sh: $file sets '$got', want '$want'" >&2
		fail=1
	fi
done <<EOF2
internal/core/core.go go=true web=false site=false mobile=false dev=false
web/src/features/service/tabs.ts go=false web=true site=false mobile=false dev=false
web/src/routes/_app.\$org.inbox.tsx go=true web=true site=false mobile=false dev=false
web/src/features/deploy/pack.ts go=true web=true site=false mobile=false dev=false
web/src/features/help/topics.ts go=true web=true site=false mobile=false dev=false
web/cli.json go=true web=true site=false mobile=true dev=false
internal/api/api.go go=true web=true site=false mobile=true dev=false
docs/guide/agents.md go=true web=true site=true mobile=false dev=false
docs/guide/guide_test.go go=true web=false site=false mobile=false dev=false
docs/decisions/0001-one-binary.md go=false web=false site=false mobile=false dev=false
docs/feature-map.md go=false web=true site=false mobile=false dev=false
docs/performance.md go=true web=true site=false mobile=false dev=false
docs/cli.md go=false web=true site=false mobile=false dev=false
internal/cli/SKILL.md go=true web=true site=false mobile=false dev=false
README.md go=false web=true site=false mobile=false dev=false
docs/roadmap.md go=false web=false site=false mobile=false dev=false
site/src/pages/index.astro go=false web=false site=true mobile=false dev=false
site/public/install.sh go=true web=false site=true mobile=false dev=false
mobile/src/app/sign-in.tsx go=false web=false site=false mobile=true dev=false
web/src/api/client.ts go=true web=true site=false mobile=true dev=false
Makefile go=true web=false site=false mobile=false dev=true
scripts/check/main.go go=true web=false site=false mobile=false dev=true
EOF2

# The tracked files Go reads: what packages embed, and what tests open by
# a relative path (scripts/check/graph.go finds both).
reads=$(go run ./scripts/check go-reads)
for f in $reads; do
	case $(classify "$f") in
	*go=true*) ;;
	*)
		echo "changes.sh: Go reads $f, but a change to it runs no Go job; add it to changes.sh's Go list" >&2
		fail=1
		;;
	esac
done
exit $fail
