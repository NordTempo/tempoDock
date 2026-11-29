#!/bin/sh
# Fails when something people read cites an architecture decision record.
# ADRs are records for agents and contributors, and a later one can
# overrule an earlier one, so the docs say what Dock does today instead.
# AGENTS.md files, code comments and scripts may cite them.
#
# Checked: every markdown file but docs/decisions/, AGENTS.md and
# CLAUDE.md files and third_party/; the design pages under docs/; the
# site's source; the API reference (web/openapi.json). With --ui, the
# built UI in web/dist instead: the bundle has no comments, so a hit there
# is copy someone sees (the web job runs it after pnpm build).
#
#   scripts/ci/no-adr-refs.sh         # in CI (the changes job) and make lint
#   scripts/ci/no-adr-refs.sh --ui    # after a UI build
set -eu

# "ADR 0093", "ADRs 0053", "[0093](decisions/0093-...)"; the leading
# non-word keeps base64 in the design sources from matching.
pattern='(^|[^A-Za-z0-9_])ADRs? ?[0-9]{2,4}|decisions/[0-9]'
hint="Say what Dock does today in plain words instead of citing an ADR (AGENTS.md)."

cd "$(git rev-parse --show-toplevel)"

if [ "${1:-}" = --ui ]; then
	[ -d web/dist/assets ] || { echo "no web/dist/assets: build the UI first (pnpm build)" >&2; exit 1; }
	if grep -rnoE ".{0,60}($pattern).{0,40}" web/dist; then
		echo >&2
		echo "The UI's copy cites ADRs. $hint" >&2
		exit 1
	fi
	exit 0
fi

if git grep -nE "$pattern" -- \
	'*.md' 'docs/*.html' 'site/src' web/openapi.json \
	':!docs/decisions' ':!AGENTS.md' ':!**/AGENTS.md' \
	':!CLAUDE.md' ':!**/CLAUDE.md' ':!third_party'; then
	echo >&2
	echo "These docs cite ADRs. $hint" >&2
	exit 1
fi
