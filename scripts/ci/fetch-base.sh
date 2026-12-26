#!/bin/sh
# Fetches the commit a push is compared with (event.before), which CI's
# shallow checkout lacks. A full clone keeps its history: only a shallow
# one is fetched into with --depth=1.
#
# Usage: scripts/ci/fetch-base.sh SHA
set -eu

if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
	git fetch -q --depth=1 origin "$1"
else
	git fetch -q origin "$1"
fi
