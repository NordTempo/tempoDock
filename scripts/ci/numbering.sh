#!/bin/sh
# Fails when a change's migration or node protocol number collides with
# main's. Parallel branches each take "main's highest + 1", and a
# duplicate migration number is no git conflict, so both merge:
#
#   - a migration the change adds must be numbered past main's highest,
#     without gaps (a database runs only migrations above its
#     user_version, so one that lands below a later one never runs);
#   - two migrations never share a number;
#   - the node protocol (internal/node/remote/protocol.go) moves at most
#     once per change, to main's + 1, and a protocol constant the change
#     adds names that number (Protocol with it), not one main has.
#
# scripts/dev/renumber fixes those after a rebase. ADRs are named by date
# and slug, which never collide: it fails on a new one named by number,
# and on a record without its row in docs/decisions/README.md (make
# generate).
#
# A pull request's checkout is its merge commit, whose first parent is the
# base branch; a push compares with the commit before it (BEFORE).
#
#   scripts/ci/numbering.sh                 # in CI
#   scripts/ci/numbering.sh origin/main     # locally, against main's tip
set -eu

base=${1:-}
if [ -z "$base" ]; then
	case "${GITHUB_EVENT_NAME:-}" in
	pull_request) base=HEAD^1 ;;
	push)
		case "${BEFORE:-}" in "" | 0000000000000000000000000000000000000000) exit 0 ;; esac
		"$(dirname "$0")/fetch-base.sh" "$BEFORE"
		base=$BEFORE
		;;
	*) echo "numbering: pass the base revision (origin/main)" >&2; exit 2 ;;
	esac
fi
cd "$(git rev-parse --show-toplevel)"
if ! git rev-parse --verify --quiet "$base^{commit}" >/dev/null; then
	echo "numbering: $base is not a commit" >&2
	exit 2
fi
# What the change added is what differs from its merge base with main (in
# CI, main itself); what main has is main's tip.
mb=$(git merge-base "$base" HEAD 2>/dev/null) || mb=$base

bad=0
fail() {
	echo "numbering: $1" >&2
	bad=1
}
fix="run scripts/dev/renumber"

# num NNNN: the number without its leading zeros.
num() {
	n=$(printf '%s' "$1" | sed 's/^0*//')
	echo "${n:-0}"
}

# check_numbered KIND DIR PATTERN: the numbered files in DIR (names
# matching PATTERN, numbered by their first four characters), gapless.
check_numbered() {
	kind=$1 dir=$2 pattern=$3
	on_main=$(git ls-tree --name-only "$base" -- "$dir/" | sed 's|.*/||' | grep -E "$pattern" | sort || true)
	in_tree=$(ls "$dir" 2>/dev/null | grep -E "$pattern" | sort || true)
	# The directory's own files, which the store embeds and the index lists.
	added=$({
		git diff --name-only --diff-filter=A --no-renames "$mb" -- "$dir"
		git ls-files --others --exclude-standard -- "$dir"
	} | grep "^$dir/[^/]*\$" | sed 's|.*/||' | grep -E "$pattern" | sort -u || true)
	highest=$(printf '%s\n' "$on_main" | tail -n 1)
	max=$(num "$(printf '%s' "$highest" | cut -c1-4)")
	want=$((max + 1))
	for f in $added; do
		n=$(printf '%s' "$f" | cut -c1-4)
		other=$(printf '%s\n' "$on_main" | grep "^$n" | grep -vx "$f" | head -n 1 || true)
		if [ -n "$other" ]; then
			fail "$kind $f: $n also exists on main as $other: $fix"
		elif [ "$(num "$n")" -le "$max" ]; then
			fail "$kind $f: $n is not past main's highest, $highest: $fix"
		elif [ "$(num "$n")" -ne "$want" ]; then
			fail "$kind $f: main's highest is $highest, so this change's ${kind}s run from $(printf '%04d' "$want") without gaps (a database never runs one below its user_version): $fix"
		fi
		want=$(($(num "$n") + 1))
	done
	# Two files with one number: told above when main has the number and
	# the change added the other.
	for n in $(printf '%s\n' "$in_tree" | cut -c1-4 | sort | uniq -d); do
		printf '%s\n' "$on_main" | grep -q "^$n" && printf '%s\n' "$added" | grep -q "^$n" && continue
		same=$(printf '%s\n' "$in_tree" | grep "^$n" | tr '\n' ' ')
		if printf '%s\n' "$added" | grep -q "^$n"; then
			fail "${kind}s ${same}share the number $n: $fix"
		else
			fail "${kind}s ${same}share the number $n on main: renumber the later one by hand"
		fi
	done
}

check_numbered migration internal/store/migrations '^[0-9]{4}_.*\.sql$'

# A new ADR is named by date and slug (docs/decisions/README.md): a
# record in the tree that isn't, and isn't on main, fails. -z keeps git
# from quoting unusual names.
dated='^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9]+(-[a-z0-9]+)*\.md$'
adrs_on_main=$(git ls-tree -z --name-only "$base" -- docs/decisions/ | tr '\0' '\n' | sed 's|.*/||')
undated=$(ls -1 docs/decisions 2>/dev/null | grep '\.md$' | grep -vx README.md | grep -vE "$dated" | grep -vxF "$adrs_on_main" || true)
while IFS= read -r f; do
	[ -n "$f" ] || continue
	fail "ADR $f: name a new record by today's date and a lowercase slug, docs/decisions/$(date +%Y-%m-%d)-short-topic.md, titled \"# Title\" with no number, and cite it as \"ADR $(date +%Y-%m-%d)-short-topic\""
done <<EOF
$undated
EOF

# The ADR index is generated (make generate): a record without its row was
# added without regenerating it.
index=docs/decisions/README.md
records=$(ls docs/decisions 2>/dev/null | grep -E '^[0-9]{4}-.*\.md$' || true)
if [ -n "$records" ] && [ ! -f "$index" ]; then
	fail "$index is missing: restore it (git checkout origin/main -- $index), then run make generate"
elif [ -n "$records" ]; then
	for f in $records; do
		# A record's id is its date and slug, or an old one's number.
		if printf '%s\n' "$f" | grep -qE "$dated"; then id=${f%.md}; else id=$(printf '%s' "$f" | cut -c1-4); fi
		grep -qF "| [$id]($f) |" "$index" ||
			fail "$index has no row for $f: run make generate"
	done
fi

# The node protocol: Protocol = N in protocol.go, and named constants
# (BuilderCapsProtocol = 43) for the version that added an op.
proto=internal/node/remote/protocol.go
# Protocol = 43 in a const block, or const Protocol int = 43.
declared='^[[:space:]]*(const[[:space:]]+)?Protocol([[:space:]]+int)?[[:space:]]*=[[:space:]]*[0-9]'
protocol_at() { # REV, or nothing for the working tree
	if [ -n "${1:-}" ]; then git show "$1:$proto" 2>/dev/null || true; else cat "$proto" 2>/dev/null || true; fi |
		grep -E "$declared" | head -n 1 | sed 's/^.*=[[:space:]]*\([0-9][0-9]*\).*$/\1/'
}
constants_at() { # REV, or nothing: "Name N" for each *Protocol = N
	pattern='Protocol([[:space:]]+int)?[[:space:]]*=[[:space:]]*[0-9]'
	if [ -n "${1:-}" ]; then
		git grep -h -E -e "$pattern" "$1" -- 'internal/node/remote/*.go' ':!*_test.go' || true
	else
		git grep -h -E --untracked -e "$pattern" -- 'internal/node/remote/*.go' ':!*_test.go' || true
	fi | sed -n 's/^.*[^A-Za-z0-9_]\([A-Za-z0-9_]*Protocol\)\([[:space:]][[:space:]]*int\)\{0,1\}[[:space:]]*=[[:space:]]*\([0-9][0-9]*\).*$/\1 \3/p'
}
p_main=$(protocol_at "$base")
p_tree=$(protocol_at)
p_mb=$(protocol_at "$mb")
if [ -f "$proto" ] && [ -z "$p_tree" ]; then
	fail "$proto: no Protocol = N to read; the protocol checks need it"
fi
if [ -n "$p_main" ] && [ -n "$p_tree" ] && [ -n "$p_mb" ]; then
	next=$((p_main + 1))
	if [ "$p_tree" != "$p_mb" ] && [ "$p_tree" -ne "$next" ]; then
		if [ "$p_tree" -le "$p_main" ]; then
			fail "node protocol: this change sets Protocol = $p_tree, which main has already: $fix"
		else
			fail "node protocol: this change sets Protocol = $p_tree, but main's is $p_main: a change moves it once, to $next"
		fi
	fi
	main_names=$(constants_at "$base" | cut -d' ' -f1)
	# A constant this change adds gates an op it adds, which only the next
	# protocol serves, so it names that protocol (even when a rebase left
	# it below main's), and Protocol moves there with it.
	claims=$(constants_at | while read -r name v; do
		[ "$name" != Protocol ] || continue
		if printf '%s\n' "$main_names" | grep -qx "$name"; then continue; fi
		if [ "$v" -le "$p_main" ]; then
			echo "$name = $v, but main has protocol $v already: $fix"
		elif [ "$v" -gt "$next" ]; then
			echo "$name = $v, but main's is $p_main: a change adds one protocol, $next"
		elif [ "$p_tree" -ne "$next" ]; then
			echo "$name = $v, but Protocol is $p_tree: set Protocol = $next, which nodes advertise"
		fi
	done)
	if [ -n "$claims" ]; then
		printf '%s\n' "$claims" | sed 's/^/numbering: node protocol: /' >&2
		bad=1
	fi
fi
exit "$bad"
