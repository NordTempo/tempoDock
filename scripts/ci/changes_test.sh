#!/bin/sh
# Checks changes.sh's classification. Run by `make lint` and CI's lint job.
#
# First a few paths and the go/web/site/mobile/dev/store each must set. Then every file Go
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
internal/core/core.go go=true web=false site=false mobile=false dev=false store=false
web/src/features/service/tabs.ts go=false web=true site=false mobile=false dev=false store=false
web/src/routes/_app.\$org.inbox.tsx go=true web=true site=false mobile=false dev=false store=false
web/src/features/deploy/pack.ts go=true web=true site=false mobile=false dev=false store=false
web/src/features/help/topics.ts go=true web=true site=false mobile=false dev=false store=false
web/cli.json go=true web=true site=false mobile=true dev=false store=false
internal/api/api.go go=true web=true site=false mobile=true dev=false store=false
docs/guide/agents.md go=true web=true site=true mobile=false dev=false store=false
docs/guide/guide_test.go go=true web=false site=false mobile=false dev=false store=false
docs/decisions/0001-one-binary.md go=false web=false site=false mobile=false dev=false store=false
docs/feature-map.md go=false web=true site=false mobile=false dev=false store=false
docs/performance.md go=true web=true site=false mobile=false dev=false store=false
docs/cli.md go=false web=true site=false mobile=false dev=false store=false
internal/cli/SKILL.md go=true web=true site=false mobile=false dev=false store=false
README.md go=false web=true site=false mobile=false dev=false store=false
docs/roadmap.md go=false web=false site=false mobile=false dev=false store=false
site/src/pages/index.astro go=false web=false site=true mobile=false dev=false store=false
site/public/install.sh go=true web=false site=true mobile=false dev=false store=false
mobile/src/app/sign-in.tsx go=false web=false site=false mobile=true dev=false store=false
web/src/api/client.ts go=true web=true site=false mobile=true dev=false store=false
Makefile go=true web=false site=false mobile=false dev=true store=true
scripts/check/main.go go=true web=false site=false mobile=false dev=true store=false
scripts/check/graph_test.go go=true web=false site=false mobile=false dev=false store=false
scripts/ci/numbering.sh go=true web=false site=false mobile=false dev=true store=false
scripts/ci/checks/layout_test.go go=true web=false site=false mobile=false dev=false store=false
scripts/perf/baseline.json go=true web=false site=false mobile=false dev=false store=false
scripts/perf/traces.go go=true web=false site=false mobile=false dev=false store=true
.golangci.yml go=true web=false site=false mobile=false dev=false store=true
cmd/dock-analytics/main.go go=true web=false site=false mobile=false dev=false store=true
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

# Every package of this module the store's module links must count as the
# store.
links=$(grep -rhoE 'github.com/NordTempo/tempoDock/internal/[a-z/]+' --include='*.go' cmd/dock-analytics | sort -u)
deps=$(go list -deps $links)
deps=$(echo "$deps" | sed -n 's|^github.com/NordTempo/tempoDock/||p')
[ -n "$deps" ] || { echo "changes_test.sh: found no package the analytics store links" >&2; exit 1; }
for p in $deps; do
	case $(classify "$p/any.go") in
	*store=true*) ;;
	*)
		echo "changes.sh: the analytics store links $p, but a change to it doesn't run the store's jobs; add it to changes.sh's store list" >&2
		fail=1
		;;
	esac
done
exit $fail
