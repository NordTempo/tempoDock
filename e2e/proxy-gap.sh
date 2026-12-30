#!/usr/bin/env bash
# The one allowance in the update's soak: an update that brings another
# dock-caddy restarts the proxy, which cuts the connections it just took and
# refuses others until it listens again. Passes, and prints the gap, when
# that explains every failure in a hammer's summary; fails, and says why,
# otherwise:
#
#   e2e/proxy-gap.sh CONTAINER OLD_SHA256 HAMMER_OUT
#
# OLD_SHA256 is the server's /usr/local/bin/caddy before the update. Every
# failure must be a refused connection, or one of at most MAX_CUT cut ones
# (EOF, connection reset), inside the proxy's one restart since the hammer
# began, and that restart no longer than MAX_MS.
set -euo pipefail
server=$1 old=$2 out=$3
MAX_MS=250 # restarts take 40 to 85 ms on a quiet dev VM
MAX_CUT=4  # one for each of the soak's workers

refuse() { echo "$server: not the proxy's restart: $*" >&2; exit 1; }

new=$(docker exec "$server" sha256sum /usr/local/bin/caddy | cut -d' ' -f1)
[[ -n $old && $new != "$old" ]] || refuse "the update didn't change dock-caddy"

read -r failed started < <(sed -nE '1s/.* failed=([0-9]+) .* started=([0-9.]+)$/\1 \2/p' "$out") || refuse "no hammer summary in $out"
read -r refused cut first last < <(awk '
	/^  failure "error: (connection refused|EOF|connection reset by peer)" x[0-9]+ first=/ {
		match($0, / x[0-9]+ /); n = substr($0, RSTART + 2, RLENGTH - 3)
		if (/"error: connection refused"/) refused += n; else cut += n
		f = $0; sub(/.* first=\+/, "", f); l = $0; sub(/.* last=\+/, "", l)
		if (first == "" || f + 0 < first) first = f + 0
		if (l + 0 > last) last = l + 0
	}
	END {printf "%d %d %.6f %.6f\n", refused, cut, first, last}' "$out")
((refused + cut == failed)) || refuse "$((failed - refused - cut)) of $failed failures are another error"
((cut <= MAX_CUT)) || refuse "$cut connections cut, at most $MAX_CUT"

restarts=$(docker exec "$server" journalctl -u dock-caddy --since "@${started%.*}" -o short-unix --no-pager |
	awk '/ Stopping dock-caddy.service/ {stop = $1} stop && /serving initial configuration/ {print stop, $1; stop = 0} END {if (stop) print stop, "never"}')
[[ -n $restarts && $restarts != *$'\n'* && $restarts != *never ]] || refuse "its restarts since the hammer began: ${restarts:-none}"

awk -v s="$server" -v n="$refused" -v cut="$cut" -v t="$started" -v first="$first" -v last="$last" -v max=$MAX_MS '{
	stop = $1 - t; up = $2 - t; ms = (up - stop) * 1000
	ok = ms <= max && first >= stop && last <= up
	printf "%s: %s: %d connections refused and %d cut from +%.3fs to +%.3fs, the changed proxy restarted from +%.3fs to +%.3fs (%d ms, at most %d)\n", \
		s, ok ? "allowed" : "not the proxy restart alone", n, cut, first, last, stop, up, ms, max >(ok ? "/dev/stdout" : "/dev/stderr")
	exit !ok
}' <<<"$restarts"
