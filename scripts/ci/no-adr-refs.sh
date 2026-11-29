#!/bin/sh
# Fails when a doc people read cites an architecture decision record.
# ADRs are records for agents and contributors, and a later one can
# overrule an earlier one, so the docs (docs/ outside decisions/, the
# README files, the site, the in-app help and the API reference, read from
# web/openapi.json) say what Dock does today instead. AGENTS.md files,
# code comments and scripts may cite them.
#
#   scripts/ci/no-adr-refs.sh    # in CI (the changes job) and make lint
set -eu

# "ADR 0093", "ADRs 0053", "[0093](decisions/0093-...)"; the leading
# non-word keeps base64 in the design sources from matching.
pattern='(^|[^A-Za-z0-9_])ADRs? ?[0-9]{2,4}|decisions/[0-9]'

if git grep -nE "$pattern" -- \
	'docs/*.md' 'docs/*.html' \
	':!docs/decisions' ':!docs/tempobase' \
	README.md CONTRIBUTING.md SECURITY.md \
	'site/src' 'web/src/features/help' web/openapi.json; then
	echo >&2
	echo "These docs cite ADRs. Say what Dock does today in plain words instead (AGENTS.md)." >&2
	exit 1
fi
