#!/usr/bin/env bash
# Fails unless the Caddy running on a test server is the one it should run:
#
#   e2e/vm/runs-caddy.sh CONTAINER FILE|SHA256     # e.g. e2e-a-cp bin/dock-caddy
set -euo pipefail
server=$1 want=$2
[[ ! -f $want ]] || want=$(sha256sum "$want" | cut -d' ' -f1)
# shellcheck disable=SC2016 # expands on the server
got=$(docker exec "$server" sh -c 'sha256sum "/proc/$(systemctl show -p MainPID --value dock-caddy)/exe"' | cut -d' ' -f1)
[[ $got != "$want" ]] || exit 0
echo "$server runs another Caddy (sha256 ${got:-unknown}) than it should ($want); its modules of Dock's: $(docker exec "$server" caddy list-modules 2>/dev/null | grep -c dock_ || true)" >&2
exit 1
