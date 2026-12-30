#!/usr/bin/env bash
# Upgrade scenario: installs release FROM on a throwaway server (a privileged
# systemd container with its own Docker, see Dockerfile), seeds it with
# realistic data, updates it to TO the way an operator does
# (`dock update apply TO`, ADR 0028) and checks that nothing was lost.
#
#   e2e/upgrade/run.sh v0.14.2 v0.24.0          # everything, then clean up
#   KEEP=1 e2e/upgrade/run.sh v0.14.2 v0.24.0   # leave the server running
#   e2e/upgrade/run.sh v0.14.2 v0.24.0 seed     # one step: up, install, seed,
#                       # snapshot, update, after, verify, failed-update, rollback, down
#
# Steps after `update`: verify compares the "before" and "after" snapshots
# and checks the new version's behaviour; failed-update checks the
# updater's own rollback with a fake release that never comes up; rollback
# goes back to FROM by hand (old binary + the pre-update database).
#
# Needs Docker on the host; releases download anonymously. Everything it
# creates is named upg-*; `down` removes it, volumes included.
set -euo pipefail

FROM=${1:?usage: run.sh FROM TO [step]}
TO=${2:?usage: run.sh FROM TO [step]}
STEP=${3:-all}
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NAME=${UPG_NAME:-upg-cp}
WORK=${UPG_WORK:-${TMPDIR:-/tmp}/upg}
IMAGE=upg-server:latest
REPO=NordTempo/tempoDock
# The versions go into URLs and paths: release versions, nothing else.
for v in "$FROM" "$TO"; do
  [[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || { echo "FROM and TO are release versions like v0.58.0, not this" >&2; exit 1; }
done

say() { printf '\n== %s\n' "$*"; }
on() { docker exec -i "$NAME" "$@"; }

# up builds the server image and starts a fresh server with FROM's assets in /root/rel.
up() {
  say "server $NAME"
  docker build -q -t "$IMAGE" "$HERE" >/dev/null
  mkdir -p "$WORK/rel"
  if [[ ! -f "$WORK/rel/$FROM/SHA256SUMS" ]]; then
    rm -rf "$WORK/rel/$FROM" && mkdir -p "$WORK/rel/$FROM"
    for f in dock-linux-amd64 "dock-install-$FROM.tar.gz" SHA256SUMS; do
      curl --proto '=https' --proto-redir '=https' -fsSL -o "$WORK/rel/$FROM/$f" "https://github.com/$REPO/releases/download/$FROM/$f"
    done
  fi
  (cd "$WORK/rel/$FROM" && grep -E " (dock-linux-amd64|dock-install-$FROM.tar.gz)\$" SHA256SUMS | sha256sum -c --quiet)
  # /var/lib/docker is an anonymous volume so `docker rm -v` takes it along.
  docker run -d --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock \
    -v /var/lib/docker --name "$NAME" --hostname "$NAME" "$IMAGE" >/dev/null
  for _ in $(seq 60); do on docker info >/dev/null 2>&1 && break; sleep 1; done
  on docker info >/dev/null
  on mkdir -p /root/rel /root/upg
  for f in dock-linux-amd64 "dock-install-$FROM.tar.gz"; do docker cp "$WORK/rel/$FROM/$f" "$NAME:/root/rel/$f"; done
  docker cp "$HERE/server/." "$NAME:/root/upg/"
}

# install runs FROM's install.sh and saves the operator token and admin password.
install() {
  say "install $FROM"
  on bash -c "cd /root/rel && tar -xzf dock-install-$FROM.tar.gz && chmod +x dock-linux-amd64 \
    && DOCK_BINARY=./dock-linux-amd64 DISABLE_TLS=true BASE_DOMAIN=upg.test LISTEN=127.0.0.1:7070 \
       ./deploy/install.sh > /root/upg/install.out 2> /root/upg/install.err"
  on bash /root/upg/lib.sh save_credentials
  own_caddy "$FROM"
}

# own_caddy VERSION fails unless the server runs VERSION's Dock Caddy, for
# a release that has one (ADR 0106).
own_caddy() {
  local sum
  sum=$(curl --proto '=https' --proto-redir '=https' -fsSL "https://github.com/$REPO/releases/download/$1/SHA256SUMS" | awk '$2 == "dock-caddy-linux-amd64" {print $1}')
  [[ -z "$sum" ]] || "$HERE/../vm/runs-caddy.sh" "$NAME" "$sum"
}

update() {
  step update "$TO"
  own_caddy "$TO"
}

# down removes the server and everything inside it.
down() {
  say "remove $NAME"
  docker rm -fv "$NAME" >/dev/null 2>&1 || true
}

step() { on bash /root/upg/"$1".sh "${@:2}"; }

case "$STEP" in
  up) up ;;
  install) install ;;
  seed) step seed ;;
  snapshot) step snapshot before ;;
  update) update ;;
  after) step snapshot after ;;
  verify) step verify ;;
  failed-update) step failed-update ;;
  rollback) step rollback ;;
  down) down ;;
  all)
    down; up; install
    step seed
    step snapshot before
    update
    step snapshot after
    step verify
    step failed-update
    step rollback
    docker cp "$NAME:/root/upg/evidence" "$WORK/evidence-$FROM-$TO"
    say "evidence in $WORK/evidence-$FROM-$TO"
    [[ -n "${KEEP:-}" ]] || down
    ;;
  *) echo "unknown step $STEP" >&2; exit 2 ;;
esac
