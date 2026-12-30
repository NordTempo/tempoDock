#!/usr/bin/env bash
# Runs what a change touches on real servers before it merges, instead of
# finding out from the nightly run: maps the files changed against
# origin/main to scenarios (e2e/affected.txt; a changed app template runs
# itself), builds this checkout, brings up a slot with two nodes
# (e2e/slot), runs them in the nightly's order and removes the slot. It
# refuses to start while this checkout has a slot up, which it would reuse.
#
#   e2e/affected.sh                 # what the change needs
#   e2e/affected.sh --list          # only print it; files on stdin with FILES=-
#   e2e/affected.sh features/move   # these instead; for a scenario you changed
#
# It ends with a Markdown table for the pull request; each scenario's log
# is in .data/affected. Exits non-zero when one failed.
set -euo pipefail
cd "$(dirname "$0")/.."

# changed prints the files changed against origin/main, untracked ones too.
changed() {
	local base
	if [[ ${FILES:-} == - ]]; then cat; else
		base=$(git merge-base origin/main HEAD) && git diff --name-only "$base" &&
			git ls-files --others --exclude-standard
	fi
}

# needed prints the scenarios the changed files need, in no order.
needed() {
	local f pattern scenarios
	while IFS= read -r f; do
		case $f in
		*_test.go) continue ;;
		internal/apptemplates/catalog/*.toml) [[ ! -f $f ]] || echo "templates/$(basename "$f" .toml)" ;;
		esac
		while read -r pattern scenarios; do
			# shellcheck disable=SC2053 # pattern is a glob
			[[ -z $pattern || $pattern == \#* || $f != $pattern ]] || tr ' ' '\n' <<<"$scenarios"
		done <e2e/affected.txt
	done
}

# in_order sorts scenarios as the nightly runs them, those not in its SUITE
# last. release.sh's share the project release/traces makes, so it joins them.
in_order() {
	local want suite
	want=$(cat)
	[[ $want != *release/* ]] || want+=$'\nrelease/traces'
	want=$(sort -u <<<"$want")
	suite=$(sed -n '/^SUITE=(/,/^)/p' e2e/nightly.sh | sed '1d;$d' | tr -s '\t ' '\n\n' | sed '/^$/d')
	grep -Fx -- "$want" <<<"$suite" || true
	grep -vFx -- "$suite" <<<"$want" || true
}

list=false
if [[ ${1:-} == --list ]]; then list=true && shift; fi
if (($#)); then scenarios=$(printf '%s\n' "$@" | in_order); else
	files=$(changed) || { echo "FAIL: can't tell what changed against origin/main; git fetch origin" >&2; exit 1; }
	scenarios=$(needed <<<"$files" | in_order)
fi
if $list; then
	[[ -z $scenarios ]] || echo "$scenarios"
	exit
fi
[[ -n $scenarios ]] || { echo "ok: e2e/affected.txt maps nothing this changes to real servers"; exit; }
refuse() { echo "FAIL: $*" >&2; exit 1; }
for s in $scenarios; do
	script=e2e/${s%%/*}.sh
	[[ -x $script ]] || refuse "no scenario $s: $script doesn't exist"
	! grep -q '^scenario_' "$script" || grep -q "^scenario_${s#*/}()" "$script" || refuse "no scenario $s: $script has no scenario_${s#*/}"
done
# give_back_lock releases a heavy lock (a file named *heavy.lock) that the
# caller holds around this run, `flock FILE e2e/affected.sh`, for the caller
# too: scenarios mostly wait for their servers, and everyone else's tests
# would wait with them.
give_back_lock() {
	local fd
	for fd in /proc/$$/fd/*; do
		[[ $(readlink "$fd") == *heavy.lock ]] || continue
		flock -u "${fd##*/}" && echo "released the heavy lock: scenarios don't need it"
	done
}
# without_slot refuses while this checkout claims a slot, up or not.
without_slot() {
	local said
	said=$(e2e/slot env 2>&1) || true
	[[ $said == *"this checkout has no slot"* ]] ||
		refuse "this checkout has a slot, which this would reuse and remove; e2e/slot down first ($said)"
}
without_slot
if grep -q '^fresh-install/' <<<"$scenarios"; then
	mkdir -p ~/.cache/dock-e2e-slots
	exec {fresh}>~/.cache/dock-e2e-slots/affected-fresh
	flock -n "$fresh" && [[ -z $(docker ps -aq --filter name=^e2e-fresh-) ]] ||
		refuse "another run has fresh-install.sh's servers (docker ps -a --filter name=e2e-fresh)"
fi
echo "running: $(tr '\n' ' ' <<<"$scenarios")"

# One run's scenarios share their projects.
export E2E_RUN=${E2E_RUN:-a$(date +%H%M%S)}
logs=.data/affected
rm -rf "$logs" && mkdir -p "$logs"
make web build caddy-binary >"$logs/build.log" 2>&1 || { tail -20 "$logs/build.log"; exit 1; }
if grep -qxE 'release/(traces|analytics)' <<<"$scenarios"; then make analytics-binary >>"$logs/build.log" 2>&1; fi
if grep -qv '^fresh-install/' <<<"$scenarios"; then
	without_slot
	e2e/slot up --nodes 2 >"$logs/up.log" 2>&1 || { tail -20 "$logs/up.log"; refuse "no servers; e2e/slot list shows what is left"; }
	# shellcheck disable=SC1090
	source "$(sed -n 's/^source //p' "$logs/up.log" | tail -1)"
	trap 'e2e/slot down "$E2E_SLOT" >/dev/null 2>&1' EXIT
fi

give_back_lock
failed=0 table=$'| Real servers | Result | Time |\n| --- | --- | --- |'
for s in $scenarios; do
	log=$logs/${s//\//-}.log start=$SECONDS result=passed
	if ! "e2e/${s%%/*}.sh" "${s#*/}" >"$log" 2>&1 </dev/null; then
		result=FAILED failed=1
		grep FAIL "$log" || tail -20 "$log"
	fi
	echo "$result: $s ($((SECONDS - start))s, $log)"
	table+=$'\n'"| $s | $result | $((SECONDS - start))s |"
done
printf '\n%s\n' "$table"
exit "$failed"
