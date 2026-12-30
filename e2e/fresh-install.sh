#!/usr/bin/env bash
# The first five minutes on a new server, as the README tells a stranger:
# on bare Debian and Ubuntu machines (no Docker, no iptables) it pipes
# deploy/install.sh into `sudo bash`, opens the console, signs
# a CLI in with a device code, deploys a template without flags it
# shouldn't need, adds a domain, installs again over the running app, and
# uninstalls (keeping data, then purging). Each step is timed; the install's messages are checked too.
#
# Then the line the README really gives, site/public/install.sh (what
# dock.nordtempo.com/install.sh serves): it takes the latest published
# release from GitHub, whatever this checkout built, so on every server it
# only has to vouch for that release and reach its install.sh (--help), and
# refuse it with another key; on the first server it installs it, too.
#
#   make web build caddy-binary && e2e/fresh-install.sh          # every distribution
#   e2e/fresh-install.sh ubuntu:24.04                             # one
#   E2E_RELEASE_DIR=dist DOCK_TRUSTED_KEYS=... e2e/fresh-install.sh   # a built release
#
# The release comes from E2E_RELEASE_DIR (a directory release: what `make
# release-local` or e2e/nightly.sh build), else one is made here from
# bin/dock, bin/dock-caddy and deploy/, signed with a throwaway key the install is told to
# trust (DOCK_TRUSTED_KEYS), so the signature check runs as for a real one.
# The CLI's own installer (install-cli.sh) installs the latest published
# release from GitHub, and so does the site's script (five requests to
# GitHub's API a run, of the 60 an address has per hour).
#
# Servers are privileged systemd containers (e2e/vm/bare.Dockerfile) in
# slot E2E_FRESH_SLOT (default e2e-fresh, subnet 10.250.255.0/24; set
# E2E_FRESH_SUBNET with another slot), removed at the end unless
# E2E_KEEP=1. Needs Docker, Go (for the throwaway signature) and openssl.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

SLOT=${E2E_FRESH_SLOT:-e2e-fresh}
SUBNET=${E2E_FRESH_SUBNET:-10.250.255.0/24}
PREFIX=${SUBNET%.*}
NET=$SLOT-net
STATE=/tmp/$SLOT
IMAGES=("$@")
((${#IMAGES[@]})) || IMAGES=(debian:12 debian:13 ubuntu:22.04 ubuntu:24.04)
FAILURES=0

log() { printf '\033[1m[%s] %s\033[0m\n' "$(date +%T)" "$*" >&2; }
fail() { printf '\033[31mFAIL: %s\033[0m\n' "$*" >&2; FAILURES=$((FAILURES + 1)); }
pass() { printf '\033[32mok: %s\033[0m\n' "$*" >&2; }

# step NAME CMD... runs CMD, timed, as one ok/FAIL line.
step() {
	local name=$1 t0=$SECONDS
	shift
	if "$@"; then pass "$name ($((SECONDS - t0))s)"; else fail "$name ($((SECONDS - t0))s)"; return 1; fi
}

# release_dir prints a directory release of bin/dock, bin/dock-caddy and
# deploy/, signed with a key made for this run; its public half goes to $STATE/trusted.
release_dir() {
	local v=v0.0.0-fresh out=$STATE/release stage
	[[ -x bin/dock && -x bin/dock-caddy ]] || { echo "no bin/dock or bin/dock-caddy; make web build caddy-binary" >&2; return 1; }
	rm -rf "$out" && mkdir -p "$out"
	cp bin/dock "$out/dock-linux-amd64"
	cp bin/dock-caddy "$out/dock-caddy-linux-amd64"
	stage=$(mktemp -d)
	cp -R deploy "$stage/deploy"
	rm -rf "$stage/deploy/demo"
	printf '%s\n' "$v" >"$stage/deploy/VERSION"
	tar --owner=0 --group=0 --numeric-owner -C "$stage" -czf "$out/dock-install-$v.tar.gz" deploy
	rm -rf "$stage"
	(cd "$out" && sha256sum -- * >SHA256SUMS)
	(umask 077 && openssl genpkey -algorithm ed25519 -out "$STATE/key.pem")
	openssl pkey -in "$STATE/key.pem" -pubout -outform DER | tail -c 32 | base64 >"$STATE/trusted"
	RELEASE_SIGNING_KEY=$(cat "$STATE/key.pem") TRUSTED_KEYS=$(cat "$STATE/trusted") \
		go run ./scripts/release/sign "$out" "$v" >/dev/null || return 1
	echo "$out"
}

mkdir -p "$STATE"
if [[ -n ${E2E_RELEASE_DIR:-} ]]; then
	REL=$(cd "$E2E_RELEASE_DIR" && pwd)
	TRUSTED=${DOCK_TRUSTED_KEYS:-}
else
	REL=$(release_dir) || exit 1
	TRUSTED=$(cat "$STATE/trusted")
fi
docker network inspect "$NET" >/dev/null 2>&1 || docker network create --subnet "$SUBNET" "$NET" >/dev/null

# The server under test, its address and its name for DNS.
C="" IP="" NAME=""
on() { docker exec "$C" "$@"; }
# laptop CMD... runs the dock CLI on the server against the console, as a
# laptop would through `ssh -L`, with a config of its own.
laptop() { docker exec -e XDG_CONFIG_HOME=/root/laptop "$C" dock "$@"; }

# install [ARGS...] pipes deploy/install.sh into bash on the server, as
# `curl -fsSL .../install.sh | sudo bash -s -- ARGS`, output in $STATE/$NAME-install.log.
# SESSION, when set, is the SSH_CONNECTION the install runs in.
install() {
	local session=()
	[[ -z ${SESSION:-} ]] || session=(-e "SSH_CONNECTION=$SESSION")
	docker exec -i "${session[@]}" -e DOCK_RELEASE_DIR=/root/release -e DOCK_TRUSTED_KEYS="$TRUSTED" \
		-e PUBLIC_IP="$IP" -e DISABLE_TLS=true -e BASE_DOMAIN="$NAME.test" -e DOCK_ADMIN_EMAIL=you@example.com \
		"$C" bash -s -- "$@" <deploy/install.sh >"$STATE/$NAME-install.log" 2>&1 ||
		{ tail -20 "$STATE/$NAME-install.log" >&2; return 1; }
}

# has PATTERN: the last install's output has PATTERN (grep -E).
has() { grep -Eq -- "$1" "$STATE/$NAME-install.log" || { echo "install output lacks: $1" >&2; return 1; }; }

first_install() {
	install --yes || return 1
	has '==> apt: iptables, docker-ce' && has 'Console   http://localhost:7070' &&
		has "ssh -L 7070:127.0.0.1:7070 root@$IP" && has 'Sign in   you@example.com with password [^ ]+ ' &&
		has 'CLI       curl -fsSL https://dock.nordtempo.com/cli.sh \| sh -s -- http://localhost:7070' &&
		has "under $NAME.test" && has 'admin token: dock_' || return 1
	! grep -q "can't check the release's signature" "$STATE/$NAME-install.log" || { echo "signature not checked" >&2; return 1; }
	PASSWORD=$(sed -n 's/.*with password \([^ ]*\) .*/\1/p' "$STATE/$NAME-install.log")
	on docker version --format '{{.Server.Version}}' >/dev/null && e2e/vm/runs-caddy.sh "$C" "$REL/dock-caddy-linux-amd64"
}

# rerun installs again over the running app, over SSH from the LAN, as an
# update does, with no HTTPS out of the server: the images are there
# already. Nothing new is created, the app keeps serving, and the tunnel
# line names the address and port the session reached.
rerun() {
	local rc=0 offline=(OUTPUT -p tcp --dport 443 -j REJECT)
	on iptables -I "${offline[@]}" || return 1
	if on docker pull -q busybox:1 >/dev/null 2>&1; then
		echo "the server still reaches Docker Hub" >&2
		rc=1
	fi
	SESSION="10.99.0.1 50123 192.0.2.10 2222" install --yes || rc=1
	on iptables -D "${offline[@]}"
	((rc == 0)) &&
		has 'ssh -p 2222 -L 7070:127\.0\.0\.1:7070 root@192\.0\.2\.10$' &&
		has 'with the admin account from the first install' && ! has 'admin token:' 2>/dev/null &&
		[[ $(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --connect-to "${APP#http://}:80:$IP:80" "$APP/") == 200 ]]
}

console() {
	on curl -fsS http://localhost:7070/ | grep -q '<html' && on curl -fsS http://localhost:7070/api/v1/health | grep -q '"ok"'
}

# cli_installer runs install-cli.sh for this server, with no terminal: it
# installs the latest published CLI and prints the login line.
cli_installer() {
	local out
	out=$(docker exec -i -e DOCK_VERSION=latest -e DOCK_INSTALL_DIR=/root/laptop/bin -e DO_NOT_TRACK=1 "$C" sh -s -- http://localhost:7070 \
		<scripts/release/install-cli.sh 2>&1) || { echo "$out" >&2; return 1; }
	grep -q 'Installed dock version v' <<<"$out" && grep -q 'Sign in with: dock login http://localhost:7070' <<<"$out" ||
		{ echo "$out" >&2; return 1; }
}

# device_login runs `dock login` and approves its code from a console
# session, as a person would in the browser.
device_login() {
	local code="" body
	docker exec -d -e XDG_CONFIG_HOME=/root/laptop "$C" sh -c 'dock login http://localhost:7070 --no-browser >/root/login.out 2>&1'
	for _ in $(seq 20); do
		code=$(on sed -n 's/.*enter the code \([A-Z0-9-]*\).*/\1/p' /root/login.out 2>/dev/null)
		[[ -n $code ]] && break
		sleep 0.5
	done
	[[ -n $code ]] || { echo "no code from dock login" >&2; return 1; }
	body=$(printf '{"email":"you@example.com","password":"%s"}' "$PASSWORD")
	on curl -fsS -o /dev/null -c /root/jar -H 'Content-Type: application/json' -H 'Origin: http://localhost:7070' \
		--data "$body" http://localhost:7070/api/v1/auth/login || return 1
	on curl -fsS -o /dev/null -b /root/jar -H 'Content-Type: application/json' -H 'Origin: http://localhost:7070' \
		--data "{\"user_code\":\"$code\"}" http://localhost:7070/api/v1/auth/cli/approve || return 1
	for _ in $(seq 20); do
		on grep -q 'Logged in as you@example.com' /root/login.out && return 0
		sleep 0.5
	done
	on cat /root/login.out >&2
	return 1
}

# answers URL CODE waits up to a minute for URL to answer CODE through Caddy.
answers() {
	local host=${1#http://}
	for _ in $(seq 60); do
		[[ $(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --connect-to "$host:80:$IP:80" "$1/") == "$2" ]] && return 0
		sleep 1
	done
	echo "$1 doesn't answer $2" >&2
	return 1
}

# template deploys a template with no --environment (the project's only
# one) and checks the URL it prints asks for Dock's login, and serves
# through Caddy once it is opened as the template's notes say.
template() {
	local out url
	laptop project create fresh >/dev/null || return 1
	out=$(laptop template use memos -p fresh 2>&1) || { echo "$out" >&2; return 1; }
	url=$(grep -Eo "http://[a-z0-9.-]+\.$NAME\.test" <<<"$out" | head -1)
	[[ -n $url ]] || { echo "no URL printed: $out" >&2; return 1; }
	answers "$url" 401 && laptop access public -p fresh -s memos >/dev/null && answers "$url" 200 && APP=$url
}

domain() {
	local out
	out=$(laptop domain add "app.$NAME.test" -p fresh -s memos --detach 2>&1) || { echo "$out" >&2; return 1; }
	grep -Eq "A +app\.$NAME\.test +.+ +$IP" <<<"$out" || { echo "no DNS record: $out" >&2; return 1; }
}

uninstall_keep() {
	install --uninstall || return 1
	! on test -e /usr/local/bin/dock && ! on systemctl is-active -q dock && on test -f /var/lib/dock/dock.db &&
		[[ -z $(on docker ps -aq --filter label=dock.managed) ]]
}

# reinstall also stands the server behind a router: a public address that
# isn't on it gets the server's own address on a second tunnel line.
reinstall() {
	on sed -i 's/^public_ip = .*/public_ip = "203.0.113.7"/' /etc/dock/config.toml &&
		install --yes && laptop project list | grep -q fresh &&
		grep -A1 '^ *From the internet:$' "$STATE/$NAME-install.log" | grep -q 'root@203\.0\.113\.7$' &&
		grep -A1 "^ *From this server's network:$" "$STATE/$NAME-install.log" | grep -q "root@$IP$" ||
		{ echo "install output lacks both labelled tunnel lines" >&2; return 1; }
}

purge() {
	install --uninstall --purge && ! on test -e /var/lib/dock && ! on id dock >/dev/null 2>&1
}

# download_fails: a release without Dock's Caddy installs Caddy's own build;
# with github.com out of reach, that download fails before anything of
# Dock's is on the server, and the message says what to do.
download_fails() {
	local rc=0
	on rm /root/release/dock-caddy-linux-amd64
	on sh -c 'echo "127.0.0.1 github.com" >>/etc/hosts'
	install --yes 2>/dev/null || rc=$?
	on sh -c 'grep -v " github.com$" /etc/hosts >/root/hosts; cat /root/hosts >/etc/hosts'
	((rc != 0)) && has "could not download Caddy .* nothing of Dock's was changed. Check that this server reaches github.com" &&
		! on test -e /usr/local/bin/dock && ! on id dock >/dev/null 2>&1
}

# site_install SCRIPT [ARGS...] pipes SCRIPT, the site's install.sh or a
# copy of it, into bash on the server; output in $STATE/$NAME-site.log. It
# runs the latest published release's install.sh, so no DOCK_RELEASE_DIR.
site_install() {
	local script=$1
	shift
	docker exec -i -e PUBLIC_IP="$IP" -e DISABLE_TLS=true -e BASE_DOMAIN="$NAME.test" -e DOCK_ADMIN_EMAIL=you@example.com \
		"$C" bash -s -- "$@" <"$script" >"$STATE/$NAME-site.log" 2>&1
}

# site_script: the site's script runs the release's install.sh only once it
# has checked it. With another release key in a copy, the published release
# is refused and nothing runs; as it is, --help gets through to install.sh.
site_script() {
	sed "s|^release_keys=.*|release_keys='bc6c45a08a65c136 $(head -c 32 /dev/zero | base64)'|" site/public/install.sh >"$STATE/other-key.sh"
	! site_install "$STATE/other-key.sh" --help && grep -q "isn't signed by a Dock release key" "$STATE/$NAME-site.log" &&
		! grep -q 'Installs Tempo Dock' "$STATE/$NAME-site.log" || { tail -5 "$STATE/$NAME-site.log" >&2; return 1; }
	site_install site/public/install.sh --help && grep -q '^Installs Tempo Dock on a Linux server' "$STATE/$NAME-site.log" ||
		{ tail -5 "$STATE/$NAME-site.log" >&2; return 1; }
}

# site_latest installs with the site's script alone, as a stranger does:
# the latest published release, its console answering, then all of it
# removed the same way.
site_latest() {
	local v latest
	latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/NordTempo/tempoDock/releases/latest) || return 1
	site_install site/public/install.sh --yes || { tail -20 "$STATE/$NAME-site.log" >&2; return 1; }
	v=$(sed -n 's/^==> download dock \(v[^ ]*\)$/\1/p' "$STATE/$NAME-site.log")
	[[ -n $v && $v == "${latest##*/}" ]] || { echo "installed \"$v\", the latest release is ${latest##*/}" >&2; return 1; }
	grep -q "^Tempo Dock $v is installed" "$STATE/$NAME-site.log" && console || { tail -20 "$STATE/$NAME-site.log" >&2; return 1; }
	site_install site/public/install.sh --uninstall --purge && ! on test -e /var/lib/dock && ! on test -e /usr/local/bin/dock
}

# bare_image IMAGE TAG makes e2e-bare:TAG, the distribution with systemd.
# One built in the last week is used as it is: every build asks Docker Hub
# for the base, anonymously, and a night of scenarios has spent its pull
# limit by then (429). Past a week it is built again, and when that fails
# the old one still serves.
bare_image() {
	local created
	created=$(docker image inspect -f '{{.Created}}' "e2e-bare:$2" 2>/dev/null) &&
		(($(date +%s) - $(date -d "$created" +%s) < 7 * 86400)) && return 0
	docker build -q -f e2e/vm/bare.Dockerfile --build-arg BASE="$1" -t "e2e-bare:$2" e2e/vm >/dev/null && return 0
	[[ -n $created ]] && log "$1: using the bare image of $created"
}

# booted C waits up to a minute for C's systemd to finish booting.
booted() {
	local state="" end=$((SECONDS + 60))
	while ((SECONDS < end)); do
		state=$(timeout $((end - SECONDS)) docker exec "$1" systemctl is-system-running --wait 2>/dev/null)
		[[ $state == @(running|degraded) ]] && return 0
		sleep 1
	done
	echo "$1: systemd is $state after a minute" >&2
	return 1
}

i=0
for image in "${IMAGES[@]}"; do
	i=$((i + 1))
	tag=${image//[:\/]/-}
	NAME=$tag C=$SLOT-$tag IP=$PREFIX.$((10 + i))
	log "$image ($C, $IP)"
	bare_image "$image" "$tag" || { fail "$image: build the bare image"; continue; }
	docker rm -f -v "$C" >/dev/null 2>&1
	docker run -d --name "$C" --hostname "$C" --privileged --cgroupns=private \
		${E2E_VM_MEMORY:+--memory "$E2E_VM_MEMORY"} --tmpfs /run --tmpfs /run/lock -v /var/lib/docker -v /var/lib/containerd \
		--network "$NET" --ip "$IP" "e2e-bare:$tag" >/dev/null || { fail "$image: start"; continue; }
	# Booted, as a server is before anyone logs in: systemd's boot work
	# (tmpfiles empties /tmp, units start) must not race the install.
	booted "$C" || {
		fail "$image: boot"
		[[ ${E2E_KEEP:-} == 1 ]] || docker rm -f -v "$C" >/dev/null 2>&1
		continue
	}
	docker cp "$REL" "$C:/root/release"
	PASSWORD="" APP=""
	step "$image: install, piped, Docker and iptables included" first_install &&
		step "$image: console answers" console &&
		step "$image: install-cli.sh with the server's address" cli_installer &&
		step "$image: dock login with a device code" device_login &&
		step "$image: template without --environment, URL printed and served" template &&
		step "$image: domain add prints the DNS record" domain &&
		step "$image: install again over SSH from the LAN, with no way to a registry, changes nothing, the app keeps serving" rerun &&
		step "$image: uninstall keeps the data" uninstall_keep &&
		step "$image: install again brings the projects back, behind a router" reinstall &&
		step "$image: uninstall --purge leaves nothing" purge &&
		step "$image: a download that fails changes nothing and says what to do" download_fails &&
		step "$image: the site's install.sh checks the release before it runs its script" site_script &&
		{ ((i > 1)) || step "$image: the site's install.sh installs the latest release, and removes it" site_latest; }
	[[ ${E2E_KEEP:-} == 1 ]] || docker rm -f -v "$C" >/dev/null
done
[[ ${E2E_KEEP:-} == 1 ]] || docker network rm "$NET" >/dev/null 2>&1

((FAILURES == 0)) && log "all passed" || log "$FAILURES failed (logs in $STATE)"
((FAILURES == 0))
