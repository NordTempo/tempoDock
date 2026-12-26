#!/bin/sh
# Writes go=, web=, site=, mobile=, dev=, store= and rest=true|false to
# $GITHUB_OUTPUT: which parts of the repo a change touches, so ci.yml runs
# only the jobs it can affect. make check (scripts/check) reads go, web and site the same way.
#
#   go    Go code and everything else that builds, tests or ships Dock:
#         lint, test, race, integration, analytics, perf-bench, the web
#         job (its pages run on the daemon) and the full perf-artifacts.
#   web   the UI under web/: the web job, and perf-artifacts' binary and
#         UI checks (the binary embeds the UI).
#   site  the landing page under site/, and the guide its docs pages
#         render (docs/guide).
#   mobile the phone app under mobile/, which type-checks against the
#         UI's API client (web/src/api).
#   dev   the local checks themselves: the Makefile, scripts/check,
#         scripts/dev and the scripts/ci shell scripts, which the macos
#         job runs on a Mac (they count as go too). Go tests under
#         scripts/ behave the same there.
#   store what the analytics and trace stores' binary is built from, and
#         how it is linted and measured: the analytics job, and perf-artifacts'
#         analytics and traces checks (they count as go too).
#   rest  the integration-rest job: every go change but one to only the
#         packages and scripts listed below, which its tests don't link. Every
#         push to main sets it, whatever it changes: its run may have
#         replaced the waiting one of a merge whose pull request skipped it.
#
# The API's contract sets go, web and mobile: its Go types and handlers, the OpenAPI
# specs generated from them, the UI's clients generated from those, and
# the recorder script the UI builds into internal/analytics, and the CLI's
# spec (web/cli.json), which Go regenerates and the UI's tests read. So do the UI
# files Go tests read (routes, the browser's pack, the help topics) and the
# site's install scripts, which Go tests run. Docs
# a binary embeds (the guide) set go; the human docs set web, whose unit
# tests parse the dock commands they print (web/src/ui/
# printedCommands.unit.test.ts); the decisions, the roadmap and other
# markdown set nothing. changes_test.sh checks all of it: every file Go
# embeds or a test reads by relative path must set go. A check that scans
# all of the UI's source belongs in the UI's unit tests (web/src/ui/
# copy.unit.test.ts), not in Go, or every UI change would run Go. A change to .github/
# runs everything, and so does anything this can't diff.
#
# A pull request's checkout is its merge commit, whose first parent is the
# base branch; a push diffs against the commit before it (event.before).
#
# Usage: scripts/ci/changes.sh, or with file names on stdin and
# CHANGES_FILES=- to classify a list (for trying it on a PR's files).
set -eu

out=${GITHUB_OUTPUT:-/dev/stdout}

all() {
	printf 'go=true\nweb=true\nsite=true\nmobile=true\ndev=true\nstore=true\nrest=true\n' >>"$out"
	exit 0
}

main=false
if [ "${CHANGES_FILES:-}" = - ]; then
	files=$(cat)
else
	case "${GITHUB_EVENT_NAME:-}" in
	pull_request) base=HEAD^1 ;;
	push)
		main=true
		case "${BEFORE:-}" in "" | 0000000000000000000000000000000000000000) all ;; esac
		git fetch -q --depth=1 origin "$BEFORE" || all
		base=$BEFORE
		;;
	*) all ;;
	esac
	files=$(git diff --no-renames --name-only "$base" HEAD) || all
fi
[ -n "$files" ] || all

go=false
web=false
site=false
mobile=false
dev=false
store=false
rest=$main
while IFS= read -r f; do
	case "$f" in
	internal/core/* | internal/api/* | internal/mcp/* | internal/cli/* | internal/store/* | internal/datapanel/* | cmd/dock/* | \
		scripts/check/* | scripts/perf/* | e2e/* | docs/* | web/* | site/* | mobile/* | *.md) ;;
	*) rest=true ;;
	esac
	case "$f" in
	scripts/perf/baseline.json) ;;
	cmd/dock-analytics/* | internal/analytics/* | deploy/analytics/* | scripts/perf/* | go.mod | go.sum | Makefile | .golangci.yml) store=true ;;
	esac
	case "$f" in
	.github/*) all ;;
	# The scripts behind the one-line installs: Go tests run them
	# (internal/update/bootstrap_test.go).
	site/public/install.sh | site/public/cli.sh)
		go=true
		site=true
		;;
	site/*) site=true ;;
	mobile/*) mobile=true ;;
	internal/apitypes/* | internal/api/* | \
		web/openapi.json | web/cli.json | web/src/api/* | \
		internal/analytics/ingest/recorder/*)
		go=true
		web=true
		mobile=true
		;;
	# Go tests read these: the reserved project names cover the routes
	# (internal/core/reserved_test.go), the browser's pack matches the
	# CLI's (internal/pack/browser_test.go), the help topics' guide links
	# open (docs/guide/guide_test.go), the
	# sign-in failures have words for every code (internal/api/sso_test.go),
	# every audit action has words (internal/core/audit_words_test.go).
	web/src/routes/* | web/src/features/deploy/pack.ts | web/src/features/help/topics.ts | web/src/features/sso/failures.ts | \
		web/src/features/audit/AuditTable.tsx)
		go=true
		web=true
		;;
	*_test.go) go=true ;;
	scripts/check/*)
		go=true
		dev=true
		;;
	*.go) go=true ;;
	Makefile | scripts/dev/* | scripts/ci/*.sh)
		go=true
		dev=true
		;;
	# Embedded in the binaries (//go:embed): the in-app guide and the built
	# UI's directory. The site builds its docs pages
	# from the guide too (site/src/content.config.ts).
	docs/guide/*)
		go=true
		web=true
		site=true
		;;
	web/dist/*) go=true ;;
	# The skill `dock skill` prints; the web unit tests parse its commands.
	internal/cli/SKILL.md)
		go=true
		web=true
		;;
	# Generated from web/src; the web job's pnpm check fails when stale.
	docs/feature-map.md) web=true ;;
	# TestEveryTimerIsListed (scripts/ci/checks) checks its timer table.
	docs/performance.md)
		go=true
		web=true
		;;
	# e2e/slot's slot table (e2e/vm/slot's TestREADMEIsTheSlotTable).
	e2e/README.md) go=true ;;
	docs/decisions/* | docs/roadmap.md) ;;
	docs/*.md | README.md | SECURITY.md | CONTRIBUTING.md | contrib/github-action/README.md) web=true ;;
	docs/* | *.md) ;;
	web/*) web=true ;;
	*) go=true ;;
	esac
done <<EOF2
$files
EOF2
[ "$go" = true ] || rest=$main
printf 'go=%s\nweb=%s\nsite=%s\nmobile=%s\ndev=%s\nstore=%s\nrest=%s\n' "$go" "$web" "$site" "$mobile" "$dev" "$store" "$rest" >>"$out"
