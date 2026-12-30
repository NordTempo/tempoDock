#!/usr/bin/env bash
# Moves the control plane onto one of its nodes (ADR 0021), as
# docs/guide/move-control-plane.md does it:
#
#   dock admin backup --move                (on the control plane)
#   install.sh --restore ARCHIVE            (on the node)
#   dock node set-control-plane             (on the other node)
#   dock server add, install.sh --node      (the old server joins again)
#
#   e2e/vm/up.sh 2 && source /tmp/<slot>/env && e2e/move-control-plane.sh
#
# Checks: a bad archive is refused before the node stops, a restore that
# fails later puts the node back, the node's
# database and app keep their containers and answer throughout, the old API
# token works at the new address, the node is the control plane's server, the
# other node follows, deploys and backups work, and the old server comes
# back as a node with its app untouched.
#
# The slot's control plane is on node1 afterwards: run it last in a slot,
# or in a slot of its own.
set -uo pipefail
source "$(dirname "$0")/lib.sh"
RUN=${E2E_RUN:-$(date +%d%H%M%S)}
OLD=$SLOT-cp NEW=$SLOT-node1 OTHER=$SLOT-node2
OLD_IP=$SUBNET_PREFIX.10 NEW_IP=$SUBNET_PREFIX.11 OTHER_IP=$SUBNET_PREFIX.12
P=mvcp-$RUN Q=mvcpold-$RUN MARKER=marker-$RUN
IMAGE=nginx:1.29-alpine
ARCHIVE=/root/dock-move.tar.gz
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"; [[ -z ${POLL:-} ]] || kill "$POLL" 2>/dev/null' EXIT

[[ $DOCK_URL == "http://$OLD_IP:7070" ]] ||
	{ echo "DOCK_URL ($DOCK_URL) is not $OLD's (http://$OLD_IP:7070); source /tmp/$SLOT/env" >&2; exit 1; }
for s in "$OLD" "$NEW" "$OTHER"; do
	docker inspect "$s" >/dev/null 2>&1 || { echo "no $s; e2e/vm/up.sh 2 first" >&2; exit 1; }
done

# stop ends the drill early: what follows needs what just failed.
stop() { fail "$*"; echo "$FAILURES failed" >&2; exit 1; }
server() { api GET "/servers/$1" | jq -r ".server.$2"; }
server_is() { [[ $(server "$1" status) == "$2" ]]; }
ids() { docker exec "$1" docker ps -q --no-trunc --filter label=dock.managed=true --filter label=dock.service | sort; }
newest_active() { [[ $(api GET "$(svc_path "$1" "$2")/releases" | jq -r 'max_by(.number).status') == active ]]; }
psql_in() {
	local id c
	id=$(api GET "$(svc_path "$P" db)" | jq -r .id)
	c=$(docker exec "$NEW" docker ps -q --filter label=dock.managed=true --filter "label=dock.service=$id" | head -1)
	docker exec "$NEW" docker exec "$c" sh -c "psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tAc \"$1\""
}
install_on() { shift; docker exec -e DOCK_BINARY=/root/dock/dock -e DOCK_CADDY=/root/dock/dock-caddy "$@"; }

# ---- apps on the node and on the control plane's server ----------------------

log "run $RUN: the control plane moves from $OLD to $NEW"
dk project create "$P" >/dev/null || stop "can't create $P"
dk project create "$Q" >/dev/null || stop "can't create $Q"
[[ $(api GET "/projects/$P/environments" | jq -r '.[0].server') == "$NEW" ]] || dk env move "$ENV_NAME" -p "$P" --to "$NEW" --yes >/dev/null 2>&1
[[ $(api GET "/projects/$Q/environments" | jq -r '.[0].server') == "$OLD" ]] || dk env move "$ENV_NAME" -p "$Q" --to "$OLD" --yes >/dev/null 2>&1
dk service create db --template postgres -p "$P" -e "$ENV_NAME" >/dev/null || stop "db not created"
for p in "$P" "$Q"; do
	dk service create web --image $IMAGE --port 80 -p "$p" -e "$ENV_NAME" >/dev/null || stop "web not created in $p"
	dk deploy -s web --image $IMAGE -p "$p" -e "$ENV_NAME" >/dev/null 2>&1 || stop "web did not deploy in $p"
done
check "db is active" wait_for 180 newest_active "$P" db
E2E_PROXY=$OLD_IP:80 HOST_OLD=$(generate_domain "$Q" web)
E2E_PROXY=$NEW_IP:80 HOST=$(generate_domain "$P" web)
E2E_PROXY=$NEW_IP:80
check "web answers on $NEW" wait_http "$HOST" / 'Welcome to nginx' 60
sleep 3
psql_in "create table move_marker (v text); insert into move_marker values ('$MARKER')" >/dev/null
check "the marker row is in db" test "$(psql_in 'select v from move_marker')" = "$MARKER"
new_before=$(ids "$NEW") old_before=$(ids "$OLD")
[[ -n $new_before && -n $old_before ]] || stop "no app containers to compare"

# Every answer of the node's app while the control plane moves.
(while sleep 0.2; do http_code "$HOST" /; echo; done) >"$TMP/codes" 2>/dev/null &
POLL=$!

# ---- the move ----------------------------------------------------------------

docker exec "$OLD" systemctl stop dock
docker exec "$OLD" dock admin backup --move -o "$ARCHIVE" >"$TMP/backup.log" 2>&1 || { cat "$TMP/backup.log" >&2; stop "the last backup failed"; }
docker exec "$OLD" systemctl disable dock >/dev/null 2>&1
docker cp -q "$OLD:$ARCHIVE" "$TMP/move.tar.gz" && docker cp -q "$TMP/move.tar.gz" "$NEW:$ARCHIVE" || stop "the archive did not copy"

head -c $(($(stat -c %s "$TMP/move.tar.gz") / 2)) "$TMP/move.tar.gz" >"$TMP/cut.tar.gz"
docker cp -q "$TMP/cut.tar.gz" "$NEW:/root/cut.tar.gz"
restore_on_node() { install_on "$NEW" -e LISTEN="$NEW_IP:7070" -e NODE_LISTEN="$NEW_IP:7443" "$NEW" /root/dock/deploy/install.sh --restore "$1"; }
node_pid() { docker exec "$NEW" systemctl show -p MainPID --value dock-node; }
node_conf() { docker exec "$NEW" sha256sum /etc/dock/config.toml; }
is_the_node() {
	docker exec "$NEW" bash -c 'systemctl is-active -q dock-node && systemctl is-enabled -q dock-node && test -f /var/lib/dock/node.toml &&
		test ! -e /etc/systemd/system/dock.service && test ! -e /etc/dock/config.node.toml && test ! -e /var/lib/dock/dock.db'
}
pid=$(node_pid) conf=$(node_conf)
if restore_on_node /root/cut.tar.gz >"$TMP/cut.log" 2>&1; then fail "a cut-short archive was restored"; else pass "a cut-short archive is refused"; fi
check "the node never stopped" test "$(node_pid)" = "$pid"
check "it is still the node" is_the_node

# In the way of the database only once the node has stopped.
docker exec "$NEW" mkdir -p /var/lib/dock/dock.db.restoring/x
if restore_on_node "$ARCHIVE" >"$TMP/late.log" 2>&1; then fail "a blocked restore went through"; else pass "a restore that fails with the node stopped is reported"; fi
check "the node was stopped for it" test "$(node_pid)" != "$pid"
check "the node is back" is_the_node
check "with its config" test "$(node_conf)" = "$conf"
docker exec "$NEW" rm -r /var/lib/dock/dock.db.restoring

restore_on_node "$ARCHIVE" >"$TMP/install.log" 2>&1 ||
	{ tail -40 "$TMP/install.log" >&2; docker exec "$NEW" journalctl -u dock --no-pager -n 40 >&2; stop "install.sh --restore failed on $NEW"; }
pass "install.sh --restore ran on $NEW"
export DOCK_URL=http://$NEW_IP:7070 API=http://$NEW_IP:7070/api/v1
wait_for 60 curl -fsS -o /dev/null "$API/health" 2>/dev/null || stop "$NEW never answered on $API"
check "the old API token works at the new address" test "$(api_status GET "/projects/$P")" = 200
check "$NEW runs the control plane" test "$(server "$NEW" local)" = true
check "$OLD waits to join" test "$(server "$OLD" status)" = revoked
check "the node daemon is gone from $NEW" docker exec "$NEW" bash -c '! systemctl is-active -q dock-node && test ! -e /etc/systemd/system/dock-node.service && test ! -e /var/lib/dock/node.toml && test ! -e /etc/dock/config.node.toml'

docker exec "$OTHER" dock node set-control-plane "$NEW_IP:7443" >/dev/null || fail "set-control-plane on $OTHER"
check "$OTHER follows" wait_for 60 server_is "$OTHER" online

sleep 5
kill "$POLL" 2>/dev/null; wait "$POLL" 2>/dev/null; POLL=
total=$(wc -l <"$TMP/codes") bad=$(grep -vc '^200$' "$TMP/codes")
# install.sh may restart Caddy for a new binary or unit; nothing longer.
if ((total > 20 && bad <= 10)); then pass "web on $NEW answered throughout ($bad of $total requests failed)"; else fail "$bad of $total requests to web on $NEW failed"; fi
check "the containers on $NEW are the same" test "$(ids "$NEW")" = "$new_before"
check "the marker row is still there" test "$(psql_in 'select v from move_marker')" = "$MARKER"

# ---- the control plane works on it -------------------------------------------

check "a deploy on $NEW" dk deploy -s web --image $IMAGE -p "$P" -e "$ENV_NAME"
check "web answers after it" wait_http "$HOST" / 'Welcome to nginx' 60
check "a backup of db" dk backup run db -p "$P" -e "$ENV_NAME"

# ---- the old server comes back as a node ---------------------------------------

token=$(dk server add "$OLD" --builder --json | jq -r '.token // .join_token')
install_on "$OLD" -e NODE_JOIN_TOKEN="$token" -e DISABLE_TLS=true -e PUBLIC_IP="$OLD_IP" "$OLD" /root/dock/deploy/install.sh --node >"$TMP/node.log" 2>&1 ||
	{ tail -30 "$TMP/node.log" >&2; fail "install.sh --node failed on $OLD"; }
check "$OLD is a node" wait_for 60 server_is "$OLD" online
check "the containers on $OLD are the same" test "$(ids "$OLD")" = "$old_before"
E2E_PROXY=$OLD_IP:80
check "its app answers" wait_http "$HOST_OLD" / 'Welcome to nginx' 60

for p in "$P" "$Q"; do dk project archive "$p" --yes >/dev/null 2>&1 || true; done
if ((${FAILURES:-0})); then
	echo "$FAILURES failed" >&2
	exit 1
fi
echo "all passed" >&2
