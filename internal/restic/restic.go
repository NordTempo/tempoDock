// Package restic builds the restic jobs that back up and restore
// stateful services (ADR 0019), and computes their schedule. It is pure:
// core runs the scripts as node jobs and records the results.
//
// Every job runs `/bin/sh -c <script>` with its parameters in environment
// variables, never spliced into the script, so names and passwords need no
// quoting. restic is mounted read-only at BinDir from a per-server volume.
package restic

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

const (
	// BinDir is where jobs find the restic binary (read-only).
	BinDir = "/dock-restic"
	// LocalVolumePrefix starts the name of the volume holding a server's
	// local repository (not off-box); core adds the install.
	LocalVolumePrefix = "dock_backups_"
	// LocalPath is where jobs mount the local repository.
	LocalPath = "/repo"
	// VolumesPath is where volume backups mount a service's volumes.
	VolumesPath = "/volumes"
	// Host is the restic host name of every snapshot, so retention groups
	// by tag alone whichever server took it.
	Host = "dock"
	// RetryLock is how long restic waits for another job's lock (prune
	// takes an exclusive one).
	RetryLock = "10m"
)

// Snapshot file names inside database snapshots.
const (
	PostgresFile = "/postgres.dump"
	RedisFile    = "/redis.rdb"
	MySQLFile    = "/mysql.sql"
	MongoFile    = "/mongodb.archive"
	LibSQLFile   = "/libsql.sql"
)

// LibSQLToken is the job environment's key for a libSQL server's token,
// which the scripts send as a bearer token over its HTTP API.
const LibSQLToken = "DOCK_LIBSQL_TOKEN"

// LibSQLReplace, set in LibSQLLoad's environment, makes the load replace
// everything the server holds rather than add to an empty one.
const LibSQLReplace = "DOCK_LIBSQL_REPLACE"

// LibSQLDump is a perl script that prints a libSQL server's SQL dump
// (GET /dump, read in one transaction, rowids kept) from
// DOCK_DB_HOST:DOCK_DB_PORT. It fails unless the server answers 200 and
// the dump ends with its COMMIT, which a cut connection loses. The
// server's image has perl, not curl.
const LibSQLDump = `use strict;
use IO::Socket::INET;
my $s = IO::Socket::INET->new(PeerAddr => $ENV{DOCK_DB_HOST}, PeerPort => $ENV{DOCK_DB_PORT}, Timeout => 30)
  or die "dock: can't reach the database: $!\n";
print $s "GET /dump?preserve_row_ids=true HTTP/1.0\r\nHost: db\r\nAuthorization: Bearer $ENV{` + LibSQLToken + `}\r\n\r\n";
my $head = '';
while (<$s>) { last if $_ eq "\r\n"; $head .= $_ }
if ($head !~ m{^HTTP/1\.\d 200 }) {
  local $/; my $body = <$s> // '';
  die "dock: the database refused the dump: " . ($head =~ m{^(HTTP\S* \d+)} ? $1 : 'no answer') . " " . substr($body, 0, 200) . "\n";
}
binmode $s; binmode STDOUT;
my ($buf, $tail) = ('', '');
while (read($s, $buf, 65536)) { print $buf; $tail = substr($tail . $buf, -16) }
$tail =~ /COMMIT;\n\z/ or die "dock: the dump ended early\n";
`

// LibSQLLoad is a perl script that loads a libSQL SQL dump from stdin into
// the server at DOCK_DB_HOST:DOCK_DB_PORT, through its HTTP API: about
// 4 MB at a time as sequence requests in one stream, so the dump's own
// BEGIN and COMMIT hold the whole load in one transaction. It cuts only
// between row inserts, which the dump writes one per line, before the
// indexes, triggers and views that may span lines. While the dump is
// slow to come (a slow upload or bucket) it keeps the stream, which the
// server ends after 10 idle seconds, open with a SELECT 1. With
// LibSQLReplace set it first drops every table and view the server holds,
// inside the dump's transaction (or one it opens, for a dump without
// BEGIN), sends the COMMIT itself once the dump ended, and refuses a dump
// that ends without one, in ROLLBACK, or goes on after it.
const LibSQLLoad = `use strict;
use IO::Select;
use IO::Socket::INET;
my $baton;
sub call {
  my $body = '{"baton":' . (defined $baton ? "\"$baton\"" : 'null') . ',"requests":[' . $_[0] . ']}';
  my $s = IO::Socket::INET->new(PeerAddr => $ENV{DOCK_DB_HOST}, PeerPort => $ENV{DOCK_DB_PORT}, Timeout => 30)
    or die "dock: can't reach the database: $!\n";
  binmode $s;
  print $s "POST /v2/pipeline HTTP/1.0\r\nHost: db\r\nAuthorization: Bearer $ENV{` + LibSQLToken + `}\r\nContent-Type: application/json\r\nContent-Length: " . length($body) . "\r\n\r\n" . $body;
  local $/; my $resp = <$s> // '';
  my ($status, $json) = $resp =~ m{^HTTP/1\.\d (\d+).*?\r\n\r\n(.*)\z}s or die "dock: no answer from the database\n";
  if ($json !~ /^\{"baton":(?:null|"[^"]*"),"base_url":[^,]*,"results":\[\{"type":"ok"/) {
    die "dock: loading the dump failed: " . ($json =~ /"message":"((?:[^"\\]|\\.)*)"/ ? $1 : "HTTP $status") . "\n";
  }
  ($baton) = $json =~ /^\{"baton":"([^"]+)"/;
  $json;
}
sub seq {
  (my $sql = $_[0]) =~ s/([\\"])/\\$1/g;
  $sql =~ s/([\x00-\x1f])/sprintf('\\u%04x', ord $1)/ge;
  call("{\"type\":\"sequence\",\"sql\":\"$sql\"}");
}
my ($in, $from, $eof, $sel) = ('', 0, 0, IO::Select->new(\*STDIN));
sub line {
  while (1) {
    my $i = index($in, "\n", $from);
    if ($i >= 0) { $from = 0; return substr($in, 0, $i + 1, '') }
    $from = length $in;
    if ($eof) { $from = 0; return length($in) ? substr($in, 0, length($in), '') : undef }
    if (defined $baton && !$sel->can_read(5)) { call('{"type":"execute","stmt":{"sql":"SELECT 1"}}'); next }
    my $n = sysread(STDIN, $in, 1048576, length $in);
    defined $n or die "dock: reading the dump failed: $!\n";
    $eof = 1 if $n == 0;
  }
}
my ($buf, $data, $replace, $begun, $done) = ('', 1, $ENV{` + LibSQLReplace + `}, 0, 0);
my %esc = (n => "\n", t => "\t", r => "\r", b => "\b", f => "\f");
sub dumped {
  my $line = $_[0];
  if ($replace) {
    if ($done) { return if $line =~ /^\s*(?:--.*)?$/; die "dock: the dump goes on after its COMMIT; import one dump at a time\n" }
    if ($line =~ /^(?:COMMIT|END)(?:\s+TRANSACTION)?\s*;\s*$/i) { $done = 1; return }
    die "dock: the dump ends in ROLLBACK, as sqlite3 writes a dump it hit errors in; nothing was imported\n" if $line =~ /^ROLLBACK\b/i;
  }
  $data = 0 if $line =~ /^CREATE (?:UNIQUE INDEX|INDEX|TRIGGER|VIEW) /;
  if ($data && length($buf) >= 4194304 && $line =~ /^INSERT INTO / && $buf =~ /\);\r?\n\z/) { seq($buf); $buf = '' }
  $buf .= $line;
}
if ($replace) {
  my ($head, $line) = ('', line());
  $line =~ s/^\xEF\xBB\xBF// if defined $line;
  while (defined $line && $line =~ /^(?:PRAGMA |--|\s*$)/i) { $head .= $line; $line = line() }
  $begun = defined $line && $line =~ /^BEGIN(?:\s+(?:DEFERRED|IMMEDIATE|EXCLUSIVE))?(?:\s+TRANSACTION)?\s*;\s*$/i;
  seq($head . ($begun ? $line : "BEGIN;\n"));
  my $drops = call('{"type":"execute","stmt":{"sql":"' . q{SELECT group_concat('DROP ' || type || ' IF EXISTS ' || char(34) || replace(name, char(34), char(34) || char(34)) || char(34) || ';', '') AS drops FROM (SELECT type, name FROM sqlite_schema WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite!_%' ESCAPE '!' ORDER BY type = 'table')} . '"}}');
  if ($drops =~ /"value":"((?:[^"\\]|\\.)*)"/) {
    (my $sql = $1) =~ s{\\(u[0-9a-fA-F]{4}|.)}{length($1) > 1 ? chr(hex(substr($1, 1))) : $esc{$1} // $1}ge;
    seq($sql);
  }
  dumped($line) if defined $line && !$begun;
}
while (defined(my $line = line())) { dumped($line) }
if ($replace) {
  die "dock: the dump ends without its COMMIT (it was cut short), so nothing was imported\n" if $begun && !$done;
  $buf .= "COMMIT;\n";
}
seq($buf) if length $buf;
call('{"type":"close"}');
`

// libSQLScripts writes LibSQLDump and LibSQLLoad where the job runs them.
const libSQLScripts = `cat > /tmp/dock-libsql-dump.pl <<'PERL'
` + LibSQLDump + `PERL
cat > /tmp/dock-libsql-load.pl <<'PERL'
` + LibSQLLoad + `PERL
`

// ClickHouseBackups is where a ClickHouse writes its BACKUPs and reads
// what it RESTOREs: inside its data volume, which the job mounts at the
// same path, as the template's start command allows
// (backups.allowed_path). A backup is written in its folder "dock", a
// restore read from "dock-restore"; the job removes both when it ends.
const ClickHouseBackups = "/var/lib/clickhouse/dock-backups"

// clickHouseAll names everything a ClickHouse backup holds: every
// database but the server's own. Users and grants live in its users
// configuration and are the new server's own, as for MySQL and MongoDB.
const clickHouseAll = `ALL EXCEPT DATABASES system, information_schema, INFORMATION_SCHEMA`

// clickHouseClient runs a statement as $CLICKHOUSE_USER (the environment
// holds the host and the password, never an argument), with no limit on
// how long the server takes to answer: a BACKUP or RESTORE answers once
// it finished.
const clickHouseClient = `clickhouse-client --receive_timeout=86400 --query`

// clickHouseReady waits for a new ClickHouse to answer on its network:
// the image's entrypoint first runs it on its loopback alone to create
// the database.
const clickHouseReady = `i=0
until clickhouse-client --query 'SELECT 1' >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -lt 120 ] || { echo "dock: the new database didn't accept connections in 2 minutes" >&2; exit 1; }
  sleep 1
done
`

// MongoPassword is the job environment's key for a MongoDB user's
// password. The tools read it from a config file the script writes
// (mongoAuth), never from their arguments, where any process on the
// server could read it.
const MongoPassword = "DOCK_MONGO_PASSWORD"

const mongoAuth = `umask 077
printf "password: '%s'\n" "$(printf '%s' "$` + MongoPassword + `" | sed "s/'/''/g")" > /tmp/dock-mongo.yaml
AT="--host=$DOCK_DB_HOST --port=$DOCK_DB_PORT --authenticationDatabase=admin --config=/tmp/dock-mongo.yaml"
`

// mongoAsk reads a line of what a MongoDB tells who speaks HTTP to it:
// mongosh takes seconds and much of a job's memory to start.
const mongoAsk = `bash -c 'exec 3<>"/dev/tcp/$DOCK_DB_HOST/$DOCK_DB_PORT"; printf "GET / HTTP/1.0\r\n\r\n" >&3; read -r _ <&3'`

const libSQLAsk = `perl -MIO::Socket::INET -e '$s = IO::Socket::INET->new("$ENV{DOCK_DB_HOST}:$ENV{DOCK_DB_PORT}") or exit 1; print $s "GET /health HTTP/1.0\r\n\r\n"; <$s>'`

const mongoReady = `i=0
until mongosh --quiet --host "$DOCK_DB_HOST" --port "$DOCK_DB_PORT" --eval 'db.runCommand({ping: 1}).ok' >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -lt 120 ] || { echo "dock: the new database didn't accept connections in 2 minutes" >&2; exit 1; }
  sleep 1
done
`

// A Postgres snapshot's one file holds the server's roles ahead of the
// dump, since restic stores one stream per snapshot and a dump that names
// a role (a policy TO tenant) only restores where the role exists:
//
//	DOCKPG1 <length of the roles SQL, 12 digits>\n   (PostgresHeaderLen bytes)
//	<pg_dumpall --roles-only --no-role-passwords>
//	<pg_dump -Fc>
//
// A stream without the header is a snapshot from before roles were saved:
// pg_dump's output alone, which starts with PGDMP.
const (
	// PostgresMagic starts the header of a Postgres snapshot's stream.
	PostgresMagic = "DOCKPG1"
	// PostgresHeaderLen is the header's length in bytes, its newline
	// included: `tail -c +22` of the stream is the roles and the dump.
	PostgresHeaderLen = len(PostgresMagic) + 1 + len(pgLenZeros) + 1

	pgLenZeros = "000000000000"

	pgLenPattern = "[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]"

	pgRolesFile = "/tmp/dock-roles.sql"

	pgHeadFile = "/tmp/dock-pg-head"

	pgLocksFile = "/tmp/dock-locks"
)

// lockedOut is why a backup's lock watch ended its session.
const lockedOut = `dock: gave up on the backup, which waited for a lock for 30 minutes: another session in the database holds it. Look in dock db sessions for one that is idle in a transaction or has long been idle, end it and back up again`

// watched starts a backup's watch on its database server, before the
// script first talks to it. ask is a command that gets any answer from the
// server, an error too. Once the server has left every ask unanswered for
// 10 minutes, the watch kills what the script runs with $DB in front, so
// the backup fails and says why instead of waiting for good; a server that
// is only slow still answers. Killing the dump rather than the job lets
// restic take its lock off the repository.
//
// $DB goes before every command that talks to the server, and unwatched
// after the last one. $WHY is a file for the reason a watch stopped the
// backup, $WATCH another watch to end with it and $CLEAN a directory to
// remove as the script exits.
func watched(ask string) string {
	return `WD="$(mktemp -d)"
WHY="$WD/why" DB="sh $WD/db" WATCH= CLEAN=
: > "$WHY"
printf '[ ! -s %s/why ] || exit 1\necho $$ > %s/pid\nexec "$@"\n' "$WD" "$WD" > "$WD/db"
(
  answered="$(date +%s)" limit=600
  while sleep 30; do
    code=0
    timeout -s KILL 30 ` + ask + ` || code=$?
    case $code in 124|137) ;; *) answered="$(date +%s)"; continue ;; esac
    [ "$(($(date +%s) - answered))" -ge "$limit" ] && pid="$(cat "$WD/pid")" && kill -0 "$pid" || continue
    echo "dock: gave up on the backup: the database server hasn't answered for 10 minutes. It may be frozen or out of resources; look at it, restart it if it stays that way, and back up again" > "$WHY"
    kill -KILL "$pid" || true
  done
) </dev/null >/dev/null 2>&1 &
ANSWERS=$!
trap '[ $? = 0 ] || cat "$WHY" >&2
kill $ANSWERS $WATCH 2>/dev/null || true
rm -rf "$WD" $CLEAN' EXIT
`
}

// unwatched ends what watched started.
const unwatched = `kill $ANSWERS $WATCH 2>/dev/null || true
ANSWERS= WATCH=
: > "$WHY"
`

const pgRoles = `$DB pg_dumpall --roles-only --no-role-passwords -l "$PGDATABASE" > ` + pgRolesFile + `
`

const pgStream = `printf "` + PostgresMagic + ` %012d\n" "$(wc -c < ` + pgRolesFile + `)" && cat ` + pgRolesFile + ` && exec pg_dump -Fc`

// pgLockWatch ends a backup's session, which fails the backup, once it has
// done nothing but wait for locks for 30 minutes: a transaction somebody
// left open would keep it, and the backups after it, waiting for good. How
// long the dump or its upload takes doesn't count. It asks over one
// connection of its own, open from the start, as what waits for the same
// lock may take all the others. Each round reads the answer to the last.
const pgLockWatch = `export PGAPPNAME=dock-backup
: > ` + pgLocksFile + `
(
  since= limit=1800
  while sleep 10; do
    waiting="$(cat ` + pgLocksFile + `)"
    : > ` + pgLocksFile + `
    echo "SELECT count(*) FROM pg_stat_activity WHERE application_name = 'dock-backup' AND wait_event_type = 'Lock';"
    if [ "${waiting:-0}" = 0 ]; then since=; continue; fi
    since="${since:-$(date +%s)}"
    [ "$(($(date +%s) - since))" -ge "$limit" ] || continue
    echo "` + lockedOut + `" > "$WHY"
    echo "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = 'dock-backup' AND wait_event_type = 'Lock';"
  done
) | PGAPPNAME=dock-lock-watch psql -XAtq >> ` + pgLocksFile + ` &
WATCH=$!
`

const pgUnpack = `{
  dd bs=1 count=21 of=` + pgHeadFile + ` 2>/dev/null
  H="$(tr -cd 'A-Z0-9 ' < ` + pgHeadFile + `)"
  case "$H" in
  "` + PostgresMagic + ` "` + pgLenPattern + `)
    N="${H#` + PostgresMagic + ` }"
    dd bs=1 count="$((1$N - 1` + pgLenZeros + `))" of=` + pgRolesFile + ` 2>/dev/null
    psql -X -q -d "$PGDATABASE" -f ` + pgRolesFile + ` 2>&1 >/dev/null | { grep -v "already exists" || true; } >&2
    pg_restore --no-owner --no-acl --exit-on-error -d "$PGDATABASE" ;;
  *)
    { cat ` + pgHeadFile + `; cat; } | pg_restore --no-owner --no-acl --exit-on-error -d "$PGDATABASE" ;;
  esac
}
`

// A shared Postgres's snapshot (BackupAllScript) holds its roles and a dump of
// each of its databases, so one can be restored without the others:
//
//	/roles.sql         pg_dumpall --roles-only --no-role-passwords
//	/roles             the roles' names, a line each: in roles.sql a setting
//	                   a project gave its role can look like a line of SQL
//	/owners            <database>|<the role that owns it>, a line each
//	/<database>.dump   pg_dump -Fc
const (
	pgAllDir    = "/tmp/dock-pg"
	pgAllRoles  = "roles.sql"
	pgAllNames  = "roles"
	pgAllOwners = "owners"
)

// PostgresOptions stand over the settings a database's owner gives it,
// which could keep the superuser out of it or make a dump leave things
// out: a job's PGOPTIONS.
const PostgresOptions = `-c role=none -c local_preload_libraries= -c idle_session_timeout=0 -c row_security=off`

// PostgresQuiet, in a job's script before it loads rows as PGUSER, keeps
// what its sessions load out of the server's log: errors, which quote the
// rows Postgres refuses and which the job still prints, and the row a
// session was at when it was ended. A login that isn't a superuser may not
// ask for that, and loads all the same.
const PostgresQuiet = `QUIET="${PGOPTIONS:-} -c log_min_messages=log -c log_min_error_statement=panic -c log_error_verbosity=terse"
if PGOPTIONS="$QUIET" psql -XAtqc 'SELECT 1' >/dev/null 2>&1; then export PGOPTIONS="$QUIET"; fi
`

// NotBackedUp starts the line in a shared database's backup that names the
// databases that couldn't be dumped, or "-" (Named). The others are in the
// snapshot.
const NotBackedUp = "dock: databases that were not backed up:"

// oddName is the case of a shared database's backup for a database, $db,
// whose name can't be a file's: it is named in $failed, and skipped.
const oddName = `-*|*[!A-Za-z0-9_-]*)
    echo "dock: the database \"$db\" has a name a backup can't hold; rename it to letters, digits, dashes and underscores" >&2
    failed="$failed ` + shownName + `"
    continue ;;`

// shownName is $db as one word, for the lines Named reads.
const shownName = `$(printf %s "$db" | sed 's/[^A-Za-z0-9_.-]/?/g; s/^-/?/')`

var pgAllDump = watched(pgAsk) + `D=` + pgAllDir + `
CLEAN="$D"
rm -rf "$D" && mkdir -p "$D"
$DB pg_dumpall --roles-only --no-role-passwords -l "$PGDATABASE" > "$D/` + pgAllRoles + `"
$DB psql -XAtq -c "SELECT rolname FROM pg_roles WHERE rolname ~ '^[A-Za-z0-9_-]+\$' ORDER BY 1" > "$D/` + pgAllNames + `"
$DB psql -XAtq -F '|' -c 'SELECT datname, pg_get_userbyid(datdba) FROM pg_database WHERE datname NOT IN ($$template0$$, $$template1$$) AND datconnlimit <> -2 AND datname NOT LIKE $$%` + data.RestoringSuffix + `$$ ORDER BY 1' > "$D/` + pgAllOwners + `"
dumped=0 failed=
while IFS='|' read -r db owner; do
  case "$db" in
  ` + oddName + `
  esac
  size="$($DB psql -XAtq -c "SELECT pg_database_size('$db')" </dev/null)" || size=0
  limit=$((` + pgAllSeconds + ` + size / 1048576)) began="$(date +%s)"
  if PGOPTIONS='` + PostgresOptions + `' timeout "$limit" $DB pg_dump -Fc --lock-wait-timeout=5min -f "$D/$db.dump" -d "$db" </dev/null; then
    dumped=$((dumped + 1))
  else
    [ "$(($(date +%s) - began))" -lt "$limit" ] || echo "dock: gave up on \"$db\", which was still being dumped after ${limit}s: a transaction in it may hold a lock" >&2
    rm -f "$D/$db.dump"
    failed="$failed $db"
  fi
done < "$D/` + pgAllOwners + `"
echo "` + NotBackedUp + `${failed:- -}" >&2
[ "$dumped" -gt 0 ]
[ ! -s "$WHY" ]
` + unwatched + `cd "$D"
`

// NotRestored starts the line that ends a shared database's restore: the
// names of the databases that didn't load, or "-" (Named). The others did.
const NotRestored = "dock: databases that were not restored:"

// pgLoad defines load FILE DATABASE OWNER ROLE, which makes a database and
// fills it from a dump. A superuser's own is filled as it is. Any other is
// filled by ROLE, a login that is only its owner's: a check or an index in
// the dump runs a project's own functions, which must not run as the
// server's superuser. Such a function may also never end, so the load has
// pgAllSeconds, and a second for each 256 KB of dump or 2000 lines of grants. The dump's grants
// come along, for its owner may have closed a function to others: the
// superuser makes them, as some are another role's, and they run no code.
// One that passed a grant on may not see into the schema any more, or be a
// new role by its name, so all of them may meanwhile, by a role of their
// own, ROLE_all. What ROLE loads stays out of the server's log, as with
// PostgresQuiet. Only a new database gets extensions: no superuser runs
// their scripts where a project can make things. The roles it makes get
// the comment $MARK, and unload ends them.
const pgLoad = pgWithin + `load() {
  [ -f "$1" ] || { echo "dock: the backup holds no \"$(basename "$1" .dump)\": it wasn't there yet, or couldn't be dumped" >&2; return 1; }
  super="$(psql -XAtq -v ON_ERROR_STOP=1 -v owner="$3" <<'SQL'
SELECT rolsuper FROM pg_roles WHERE rolname = :'owner';
SQL
)"
  case "$super" in
  t)
    psql -Xq -v ON_ERROR_STOP=1 -v db="$2" >/dev/null <<'SQL'
SELECT format('CREATE DATABASE %I', :'db') WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = :'db') \gexec
SQL
    pg_restore --no-owner --no-acl --exit-on-error -d "$2" "$1"
    return ;;
  f) ;;
  *) echo "dock: the role \"$3\", which owns \"$2\", isn't there" >&2; return 1 ;;
  esac
  P="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
  there="$(psql -XAtq -v ON_ERROR_STOP=1 -v db="$2" <<'SQL'
SELECT 1 FROM pg_database WHERE datname = :'db';
SQL
)"
  if [ -z "$there" ]; then
    psql -Xq -v ON_ERROR_STOP=1 -v db="$2" -v owner="$3" >/dev/null <<'SQL'
CREATE DATABASE :"db" OWNER :"owner";
REVOKE ALL ON DATABASE :"db" FROM PUBLIC;
SQL
    psql -Xq -v ON_ERROR_STOP=1 -d "$2" >/dev/null <<'SQL'
SELECT 'CREATE EXTENSION IF NOT EXISTS vector' FROM pg_available_extensions WHERE name = 'vector' \gexec
SQL
  fi
  psql -Xq -1 -v ON_ERROR_STOP=1 -v owner="$3" -v role="$4" -v mark="$MARK" >/dev/null <<SQL
CREATE ROLE :"role" LOGIN PASSWORD '$P' IN ROLE :"owner";
ALTER ROLE :"role" SET log_min_messages = 'log';
ALTER ROLE :"role" SET log_min_error_statement = 'panic';
ALTER ROLE :"role" SET log_error_verbosity = 'terse';
COMMENT ON ROLE :"role" IS :'mark';
SQL
  pg_restore -l "$1" > "$1.all"
  awk '$4 == "ACL" || $2 == ` + defaultACLs + ` || ($4 == "COMMENT" && $6 == "EXTENSION") { next } 1' "$1.all" > "$1.toc"
  awk '$4 == "ACL" || $2 == ` + defaultACLs + `' "$1.all" > "$1.acl"
  (
    export PGOPTIONS="-c synchronous_commit=off" PGUSER="$4" PGPASSWORD="$P"
    within $((` + pgAllSeconds + ` + $(wc -c < "$1") / 262144)) "$2" pg_restore --no-owner --no-acl --role="$3" --exit-on-error -L "$1.toc" -d "$2" "$1"
  )
  [ -s "$1.acl" ] || return 0
  PGOPTIONS='` + PostgresOptions + ` -c search_path=pg_catalog -c lock_timeout=5s' psql -Xq -v ON_ERROR_STOP=1 -v role="$4_all" -v mark="$MARK" -d "$2" >/dev/null <<'SQL'
BEGIN;
CREATE ROLE :"role";
COMMENT ON ROLE :"role" IS :'mark';
COMMIT;
SELECT format('GRANT USAGE ON SCHEMA %I TO %I', nspname, :'role') FROM pg_namespace WHERE nspname !~ '^pg_' \gexec
\set ON_ERROR_STOP 0
SELECT format('GRANT %I TO %I', :'role', rolname) FROM pg_roles WHERE NOT rolsuper AND rolname !~ '^pg_' AND rolname <> :'role' \gexec
SQL
  grants="$(pg_restore --no-owner -L "$1.acl" -f - "$1" | wc -l)"
  within $((` + pgAllSeconds + ` + grants / 2000)) "$2" env PGOPTIONS='` + PostgresOptions + ` -c synchronous_commit=off' pg_restore --no-owner --exit-on-error -L "$1.acl" -d "$2" "$1"
}
`

// defaultACLs is pg_default_acl's number in Postgres, by which a dump's
// list tells default grants from what a project named "ACL".
const defaultACLs = "826"

const pgAllSeconds = "600"

// pgWithin defines within SECONDS DATABASE COMMAND..., which fails and says
// so when the command takes longer.
const pgWithin = `within() {
  limit="$1" loading="$2" began="$(date +%s)"
  shift 2
  timeout "$limit" "$@" && return
  [ "$(($(date +%s) - began))" -lt "$limit" ] || echo "dock: gave up on \"$loading\", which was still loading after ${limit}s" >&2
  return 1
}
`

// pgUnload defines unload ROLE DATABASE, which ends what load's ROLE still
// does and drops the roles it made. One that another project holds on to
// stays, for data.Sharer to drop.
const pgUnload = `unload() {
  PGOPTIONS='-c lock_timeout=5s' psql -Xq -v role="$1" >/dev/null <<'SQL'
SELECT 'SELECT pg_terminate_backend(pid, 10000) FROM pg_stat_activity WHERE usename = ' || quote_literal(rolname),
  format('ALTER ROLE %I NOLOGIN', rolname), format('DROP ROLE %I', rolname) FROM pg_roles WHERE rolname = :'role' \gexec
SQL
  PGOPTIONS='` + PostgresOptions + ` -c search_path=pg_catalog -c lock_timeout=5s' psql -Xq -v role="$1_all" -d "$2" >/dev/null <<'SQL' || true
SELECT format('DROP OWNED BY %I', rolname), format('DROP ROLE %I', rolname) FROM pg_roles WHERE rolname = :'role' \gexec
SQL
}
`

// RestoreDatabaseScript is the job script that loads one database of a
// shared Postgres's snapshot, DOCK_DATABASE, into another one of the
// running server, DOCK_INTO, which is empty and DOCK_OWNER's
// (RestoreDatabaseEnv). Roles that the snapshot has and the server doesn't,
// which the data's grants may name, are made too; all the roles it makes
// bear data.RestoreMark, for data.Sharer to drop.
const RestoreDatabaseScript = prelude + PostgresQuiet + pgLoad + pgUnload + `MARK='` + data.RestoreMark + `'
D=` + pgAllDir + `
trap 'rm -rf "$D"' EXIT
rm -rf "$D" && mkdir -p "$D"
$R restore --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" --target "$D" --include "/$DOCK_DATABASE.dump" --include "/` + pgAllNames + `" >/dev/null
while IFS= read -r role; do
  psql -Xq -1 -v ON_ERROR_STOP=1 -v role="$role" -v mark="$MARK" >/dev/null <<'SQL' || true
SELECT format('CREATE ROLE %I', :'role'), format('COMMENT ON ROLE %I IS %L', :'role', :'mark')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'role') \gexec
SQL
done < "$D/` + pgAllNames + `"
role="dock_restore_$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
set +e
(set -e; load "$D/$DOCK_DATABASE.dump" "$DOCK_INTO" "$DOCK_OWNER" "$role") </dev/null
code=$?
set -e
unload "$role" "$DOCK_INTO"
exit "$code"
`

// RestoreDatabaseEnv is the job environment of RestoreDatabaseScript:
// RestoreEnv's, with the database in the snapshot and where it goes.
func RestoreDatabaseEnv(snapshot string, target Source, repo Repo, database, into, owner string) map[string]string {
	env := RestoreEnv(snapshot, target, repo)
	env["DOCK_DATABASE"], env["DOCK_INTO"], env["DOCK_OWNER"] = database, into, owner
	return env
}

const pgAllLoad = pgLoad + pgUnload + `MARK=
D=` + pgAllDir + `
trap 'rm -rf "$D"' EXIT
rm -rf "$D" && mkdir -p "$D"
$R restore --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" --target "$D" >/dev/null
psql -X -q -f "$D/` + pgAllRoles + `" 2>&1 >/dev/null | { grep -v "already exists" || true; } >&2
role="dock_restore_$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
n=0 loaded=0 failed=
while IFS='|' read -r db owner; do
  n=$((n + 1))
  set +e
  (set -e; load "$D/$db.dump" "$db" "$owner" "${role}_$n") </dev/null
  code=$?
  set -e
  unload "${role}_$n" "$db"
  if [ "$code" = 0 ]; then loaded=$((loaded + 1)); else failed="$failed ` + shownName + `"; fi
done < "$D/` + pgAllOwners + `"
echo "` + NotRestored + `${failed:- -}" >&2
[ "$loaded" -gt 0 ]
`

const mysqlTools = `CLIENT="$(command -v mariadb || command -v mysql)"
DUMP="$(command -v mariadb-dump || command -v mysqldump)"
AT="-h $DOCK_DB_HOST -P $DOCK_DB_PORT -u root"
`

// mysqlLockWatch is pgLockWatch for MySQL and MariaDB: it ends a session of
// this job's, known by its address, whose statement has waited for a lock
// for 30 minutes. The server says what a statement waits for and when it
// began, and a dump gets its locks before a row is read, so how long the
// rows take doesn't count. It prints why it ends one. Its own connection may
// idle between rounds, whatever the server's wait_timeout.
const mysqlLockWatch = `(
  limit=1800
  while sleep 10; do
    echo "SET @stop = COALESCE((SELECT CONCAT('KILL ', MIN(ID)) FROM information_schema.PROCESSLIST WHERE LOCATE(CONCAT(SUBSTRING_INDEX(USER(), '@', -1), ':'), HOST) = 1 AND STATE LIKE 'Waiting for%' AND TIME >= $limit), 'DO 0'); SELECT '` + lockedOut + `' FROM DUAL WHERE @stop <> 'DO 0'; PREPARE stop FROM @stop; EXECUTE stop;"
  done
) 2>/dev/null | $CLIENT $AT -N --unbuffered --force --init-command='SET SESSION wait_timeout = 3600' >> "$WHY" &
WATCH=$!
`

// mysqlWatched is watched for MySQL and MariaDB, after mysqlTools: from
// then on their client and dump tool run with $DB.
func mysqlWatched(more string) string {
	return watched("$CLIENT $AT -e 'SELECT 1'") + more + `CLIENT="$DB $CLIENT" DUMP="$DB $DUMP"
`
}

const pgAsk = `psql -XAtqc 'SELECT 1'`

const mysqlNames = `set -f
IFS='
'
set -- $DBS
unset IFS
set +f
for db in "$@"; do
  case "$db" in -*) echo "dock: the database \"$db\" has a name that starts with a dash, which the dump tool reads as an option; rename it" >&2; exit 1 ;; esac
done
`

// A shared MySQL's or MariaDB's snapshot (BackupAllScript) holds a dump of
// each of its databases, so one that can't be read keeps no other back:
//
//	/databases         their names, a line each
//	/<database>.sql    mysqldump --databases <database>
const (
	mysqlAllDir   = "/tmp/dock-mysql"
	mysqlAllNames = "databases"
)

const mysqlOwn = `^(information_schema|performance_schema|mysql|sys)$`

var mysqlAllDump = mysqlTools + mysqlWatched("") + `D=` + mysqlAllDir + `
CLEAN="$D"
rm -rf "$D" && mkdir -p "$D"
$CLIENT $AT -N -e "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA" > "$D/all"
dumped=0 failed=
while IFS= read -r db; do
  echo "$db" | grep -Eq '` + mysqlOwn + `' && continue
  case "$db" in
  ` + oddName + `
  esac
  size="$(timeout 30 $CLIENT $AT -N -e "SELECT CAST(COALESCE(SUM(DATA_LENGTH), 0) AS UNSIGNED) FROM information_schema.TABLES WHERE TABLE_SCHEMA = '$db'" </dev/null)" || size=0
  echo "$db" >> "$D/` + mysqlAllNames + `"
  limit=$((` + pgAllSeconds + ` + size / 1048576)) began="$(date +%s)"
  if timeout "$limit" $DUMP $AT --single-transaction --routines --triggers --events --databases "$db" > "$D/$db.sql" </dev/null; then
    dumped=$((dumped + 1))
  else
    [ "$(($(date +%s) - began))" -lt "$limit" ] || echo "dock: gave up on \"$db\", which was still being dumped after ${limit}s: a transaction in it may hold a lock" >&2
    rm -f "$D/$db.sql"
    failed="$failed $db"
  fi
done < "$D/all"
rm "$D/all"
echo "` + NotBackedUp + `${failed:- -}" >&2
[ "$dumped" -gt 0 ]
[ ! -s "$WHY" ]
` + unwatched + `cd "$D"
`

// mysqlAllLoad loads each dump as a login that may do nothing outside its
// one database, for a project wrote what is in it. That login is also who
// the views, triggers, routines and events work as from then on, whoever
// made them: so it stays, locked.
const mysqlAllLoad = pgWithin + `D=` + mysqlAllDir + `
trap 'rm -rf "$D"' EXIT
rm -rf "$D" && mkdir -p "$D"
$R restore --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" --target "$D" >/dev/null
load() {
  [ -f "$D/$1.sql" ] || { echo "dock: the backup holds no \"$1\", which couldn't be dumped" >&2; return 1; }
  P="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
  on="$(echo "$1" | sed 's/_/\\_/g')"
  printf '%s\n' "CREATE USER '$2'@'%' IDENTIFIED BY '$P'; GRANT ALL PRIVILEGES ON \` + "`" + `$on\` + "`" + `.* TO '$2'@'%';" | $CLIENT $AT
  export MYSQL_PWD="$P"
  sed -E '` + mysqlDefiners + `' "$D/$1.sql" > "$D/$1.load"
  rm "$D/$1.sql"
  within $((` + pgAllSeconds + ` + $(wc -c < "$D/$1.load") / 1048576)) "$1" \
    sh -c 'f="$1"; shift; exec "$@" < "$f"' sh "$D/$1.load" "$CLIENT" -h "$DOCK_DB_HOST" -P "$DOCK_DB_PORT" -u "$2" --binary-mode
}
n=0 loaded=0 failed=
while IFS= read -r db; do
  n=$((n + 1))
  set +e
  (set -e; load "$db" "dock_restored_$n") </dev/null
  code=$?
  set -e
  $CLIENT $AT -e "ALTER USER IF EXISTS 'dock_restored_$n'@'%' ACCOUNT LOCK" </dev/null || code=1
  rm -f "$D/$db.sql" "$D/$db.load"
  if [ "$code" = 0 ]; then loaded=$((loaded + 1)); else failed="$failed $db"; fi
done < "$D/` + mysqlAllNames + `"
echo "` + NotRestored + `${failed:- -}" >&2
[ "$loaded" -gt 0 ]
`

// mysqlDefiners takes out of a dump who its views, triggers, routines and
// events work as. A row never starts a line like these do.
const mysqlDefiners = `s/^(CREATE |\/\*!50[0-9]+ (CREATE\*\/ \/\*!50[0-9]+ )?)DEFINER=` + mysqlQuoted + "@" + mysqlQuoted + ` ?/\1/`

// mysqlQuoted is a name as a dump quotes it: in double quotes for a routine
// or trigger that was made under ANSI_QUOTES.
const mysqlQuoted = "(`([^`]|``)*`|\"([^\"]|\"\")*\")"

// Named are the databases a job names on the last line that starts with
// prefix (NotBackedUp, NotRestored), such as "docs, my-app"; empty when it
// names none. Pass the whole output: what a project's own code prints comes
// before that line and may look like it, and much can follow it.
func Named(output, prefix string) string {
	var names string
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			names = rest
		}
	}
	list := strings.Fields(names)
	if len(list) == 1 && list[0] == "-" {
		return ""
	}
	return strings.Join(list, ", ")
}

// Repo is a restic repository and how to open it.
type Repo struct {
	// URL names the repository: s3:<endpoint>/<bucket>/<path> (restic's
	// own), sftp://user@host:port/<path> or webdav:<url>/<path> (a Remote);
	// empty is the server's local one.
	URL                                  string
	AccessKeyID, SecretAccessKey, Region string
	// PathStyle addresses the bucket in the URL's path; false puts it in
	// the host name (restic's s3.bucket-lookup).
	PathStyle bool
	// Remote is set for an SFTP or WebDAV repository, which restic reaches
	// through rclone.
	Remote   *Remote
	Password string
}

// Local reports whether r is a server's local repository (not off-box).
func (r Repo) Local() bool { return r.URL == "" }

// Env is the restic environment for r.
func (r Repo) Env() map[string]string {
	env := map[string]string{"RESTIC_PASSWORD": r.Password, "RESTIC_REPOSITORY": LocalPath, "RESTIC_CACHE_DIR": "/tmp/restic-cache"}
	if r.Local() {
		return env
	}
	r.reach(env, "RESTIC_REPOSITORY", rcloneRemote)
	if r.Remote != nil {
		env["DOCK_STORAGE"] = r.URL
	}
	return env
}

// reach sets env's repository variable (RESTIC_REPOSITORY or
// RESTIC_FROM_REPOSITORY) for r and what restic needs to open it, naming
// its rclone remote remote. Options add to DOCK_RESTIC_OPTS.
func (r Repo) reach(env map[string]string, variable, remote string) {
	if r.Remote != nil {
		env[variable] = "rclone:" + remote + ":" + r.Remote.Path
		maps.Copy(env, r.Remote.env(remote))
		env[rcloneConfig] = "/dev/null"
		addOpt(env, "-o rclone.program="+RcloneDir+"/rclone")
		return
	}
	env[variable] = r.URL
	if r.AccessKeyID != "" {
		env["AWS_ACCESS_KEY_ID"] = r.AccessKeyID
		env["AWS_SECRET_ACCESS_KEY"] = r.SecretAccessKey
	}
	if r.Region != "" {
		env["AWS_DEFAULT_REGION"] = r.Region
	}
	lookup := "dns"
	if r.PathStyle {
		lookup = "path"
	}
	addOpt(env, "-o s3.bucket-lookup="+lookup)
}

func addOpt(env map[string]string, opt string) {
	cur := env["DOCK_RESTIC_OPTS"]
	if !strings.Contains(" "+cur+" ", " "+opt+" ") {
		env["DOCK_RESTIC_OPTS"] = strings.TrimSpace(cur + " " + opt)
	}
}

// S3URL is the restic URL of the repository in folder path of bucket at
// endpoint: s3:<endpoint>/<bucket>/<path>.
func S3URL(endpoint, bucket, path string) string {
	u := "s3:" + strings.TrimRight(endpoint, "/") + "/" + bucket
	if p := strings.Trim(path, "/"); p != "" {
		u += "/" + p
	}
	return u
}

// ParseS3URL splits an s3:<endpoint>/<bucket>[/path] repository URL. An
// endpoint without a scheme is https, as restic takes it.
func ParseS3URL(u string) (endpoint, bucket, path string, err error) {
	rest, ok := strings.CutPrefix(u, "s3:")
	if !ok || rest == "" {
		return "", "", "", fmt.Errorf("%q is not an s3: repository URL", u)
	}
	scheme := "https://"
	for _, s := range []string{"https://", "http://"} {
		if r, ok := strings.CutPrefix(rest, s); ok {
			scheme, rest = s, r
			break
		}
	}
	host, rest, _ := strings.Cut(rest, "/")
	bucket, path, _ = strings.Cut(rest, "/")
	if host == "" || bucket == "" {
		return "", "", "", fmt.Errorf("%q names no bucket: s3:https://<endpoint>/<bucket>[/path]", u)
	}
	return scheme + host, bucket, strings.Trim(path, "/"), nil
}

// Label names a repository URL for people: "local" for a server's own.
func Label(repository string) string { return cmp.Or(repository, "local") }

// ValidPath checks a folder in a bucket for a repository: relative,
// slash-separated names of letters, digits, dots, dashes and underscores.
func ValidPath(p string) error {
	if p == "" || len(p) > 200 {
		return errors.New("the folder must be 1 to 200 characters, like dock-backups")
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
		}) {
			return fmt.Errorf("%q is not a folder: names of letters, digits, dots, dashes and underscores, separated by slashes", p)
		}
	}
	return nil
}

// ValidateURL checks a repository URL a person typed: empty (local) or
// s3:<endpoint>/<bucket>[/path]. SFTP and WebDAV repositories come from
// storage connections only.
func ValidateURL(u string) error {
	if u == "" {
		return nil
	}
	rest, ok := strings.CutPrefix(u, "s3:")
	if !ok || rest == "" || strings.ContainsAny(u, " \t\n") {
		return errors.New("the repository must be an S3 URL like s3:https://s3.eu-central-1.amazonaws.com/bucket/dock (or empty for local repositories)")
	}
	return nil
}

// Retention is how many snapshots forget keeps per service.
type Retention struct {
	Daily, Weekly, Monthly int
}

// Tag is the restic tag of a service's scheduled snapshots.
func Tag(serviceID int64) string { return "dock-s" + strconv.FormatInt(serviceID, 10) }

// ManualTag is the restic tag of the snapshots of a service's manual
// backups, which have their own retention (KeepManual, ADR 0095): with
// Tag the daily rule would remove an earlier backup of the same day.
func ManualTag(serviceID int64) string { return Tag(serviceID) + "-manual" }

// KeepManual is how many manual backups of a service are kept.
const KeepManual = 5

// Source is what one backup reads.
type Source struct {
	Kind apitypes.BackupKind
	// ServiceID tags the snapshots.
	ServiceID int64
	// Host and Port reach the database on the environment network
	// (postgres, redis, mysql, mongodb).
	Host string
	Port int
	// User, Password and Database are the owner's credentials (postgres;
	// mongodb uses User and Password, redis and mysql Password only).
	User, Password, Database string
}

// Reaching a repository: restic retries a backend that doesn't answer
// (connection refused, no route, DNS) for a long time without a word, so
// a job behind the app firewall pointed at a loopback or private endpoint
// hung with no log line. Every job first reads the repository's config
// under reachTimeout, which a reachable repository answers in a second
// (or with "doesn't exist" for a new one); only that probe has a
// deadline, the work after it runs as long as its data takes.
const (
	reachTimeout = "60"
	// UnreachableExit is a job's exit code when a repository didn't
	// answer within reachTimeout; its last output line says which. The
	// prelude spells it out (unreachableExit) to stay a constant.
	UnreachableExit = 75
	unreachableExit = "75"
)

// shell starts every job script. Scripts run restic as $R, which is quiet:
// a call that waits for another job's lock otherwise says so on stdout, in
// front of the dump or list the script reads there.
const shell = `set -eu
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi
R="` + BinDir + `/restic --quiet ${DOCK_RESTIC_OPTS:-}"
T=""
if command -v timeout >/dev/null 2>&1; then T="timeout -s KILL ` + reachTimeout + `"; fi
reach() {
  rc=0
  RESTIC_REPOSITORY="$1" RESTIC_PASSWORD="$2" $T $R cat config --no-lock </dev/null >/dev/null 2>&1 || rc=$?
  case $rc in 124|137)
    echo "dock: can't reach the backup storage at ${3:-${1#s3:}} from a backup job (no answer in ` + reachTimeout + `s). Jobs run in a container behind the app firewall: a loopback endpoint never works and a private one must be in [network] allow_private. Fix the storage endpoint and run it again" >&2
    exit ` + unreachableExit + ` ;;
  esac
}
unstale() {
  [ "$rc" = 0 ] || return 0
  RESTIC_REPOSITORY="$1" RESTIC_PASSWORD="$2" $R unlock </dev/null >&2 || true
}
`

const prelude = shell + `reach "$RESTIC_REPOSITORY" "$RESTIC_PASSWORD" "${DOCK_STORAGE:-}"
unstale "$RESTIC_REPOSITORY" "$RESTIC_PASSWORD"
`

// RepoMissing is what FindScript prints when the repository isn't there.
const RepoMissing = "dock-repository-missing"

// FindScript prints RepoMissing unless the job's repository can be opened.
// It runs in the restic image.
const FindScript = shell + `reach "$RESTIC_REPOSITORY" "$RESTIC_PASSWORD" "${DOCK_STORAGE:-}"
[ "$rc" = 0 ] || echo ` + RepoMissing + `
`

// CreateScript creates the job's repository unless it exists. Two at once
// on a new one break it, so jobs that back up go through jobrun's
// Runner.Backup, which runs it one at a time. It runs in the restic image.
const CreateScript = shell + `reach "$RESTIC_REPOSITORY" "$RESTIC_PASSWORD" "${DOCK_STORAGE:-}"
[ "$rc" = 0 ] || $R init >/dev/null
`

const retention = `if ! $R forget --retry-lock ` + RetryLock + ` --tag "$DOCK_TAG" --group-by tags --keep-daily "$DOCK_KEEP_DAILY" --keep-weekly "$DOCK_KEEP_WEEKLY" --keep-monthly "$DOCK_KEEP_MONTHLY" --prune >/dev/null; then
  echo "dock: retention (forget --prune) failed; older snapshots are kept" >&2
fi
if [ -n "${DOCK_MANUAL_TAG:-}" ]; then
  if ! $R forget --retry-lock ` + RetryLock + ` --tag "$DOCK_MANUAL_TAG" --group-by tags --keep-last ` + keepManual + ` --prune >/dev/null; then
    echo "dock: retention of manual backups (forget --prune) failed; older ones are kept" >&2
  fi
fi
echo ` + SnapshotsMarker + `
$R snapshots --json --retry-lock ` + RetryLock + ` --tag "$DOCK_TAG" ${DOCK_MANUAL_TAG:+--tag "$DOCK_MANUAL_TAG"} || true
`

const keepManual = "5"

// SnapshotsMarker precedes the snapshot list in a backup's output.
const SnapshotsMarker = "dock-snapshots:"

const backupFlags = `--json --retry-lock ` + RetryLock + ` --host ` + Host + ` --tag "${DOCK_SNAPSHOT_TAG:-$DOCK_TAG}"`

// BackupScript is the job script for src: dump with the database's own
// tool (or read the mounted volumes), stream into restic, apply retention.
// It runs in the database's image (postgres, redis) or the restic image
// (volume).
func BackupScript(kind apitypes.BackupKind) (string, error) {
	var run string
	switch kind {
	case apitypes.BackupPostgres:

		run = watched(pgAsk) + pgLockWatch + pgRoles + `$R backup ` + backupFlags + ` --stdin-filename ` + strings.TrimPrefix(PostgresFile, "/") + ` --stdin-from-command -- $DB sh -c '` + pgStream + `' sh
` + unwatched + `rm -f ` + pgRolesFile + `
`
	case apitypes.BackupRedis:

		run = watched(`redis-cli -h "$DOCK_DB_HOST" -p "$DOCK_DB_PORT" ping`) + `$DB redis-cli -h "$DOCK_DB_HOST" -p "$DOCK_DB_PORT" --rdb /tmp/dock.rdb >/dev/null
` + unwatched + `$R backup ` + backupFlags + ` --stdin-filename ` + strings.TrimPrefix(RedisFile, "/") + ` --stdin-from-command -- cat /tmp/dock.rdb
rm -f /tmp/dock.rdb
`
	case apitypes.BackupMySQL:

		run = mysqlTools + mysqlWatched(mysqlLockWatch) + `DBS="$($CLIENT $AT -N -e 'SHOW DATABASES' | grep -Ev '` + mysqlOwn + `')"
[ -n "$DBS" ] || { echo "dock: the server has no databases to back up" >&2; exit 1; }
` + mysqlNames + `$R backup ` + backupFlags + ` --stdin-filename ` + strings.TrimPrefix(MySQLFile, "/") + ` --stdin-from-command -- $DUMP $AT --single-transaction --routines --triggers --events --databases "$@"
` + unwatched
	case apitypes.BackupMongoDB:

		run = mongoAuth + watched(mongoAsk) + `$R backup ` + backupFlags + ` --stdin-filename ` + strings.TrimPrefix(MongoFile, "/") + ` --stdin-from-command -- $DB mongodump $AT --username="$DOCK_DB_USER" --archive --quiet
` + unwatched + `rm -f /tmp/dock-mongo.yaml
`
	case apitypes.BackupClickHouse:
		// The server's own BACKUP into its volume, then its files into
		// restic: a table's parts are immutable, so unchanged ones cost
		// nothing in the next snapshot. Each table is read at one moment.
		run = watched(`clickhouse-client --query 'SELECT 1'`) + `B=` + ClickHouseBackups + `
rm -rf "$B/dock"
CLEAN="$B/dock"
$DB ` + clickHouseClient + ` "BACKUP ` + clickHouseAll + ` TO File('dock/')" >/dev/null
` + unwatched + `cd "$B/dock"
$R backup ` + backupFlags + ` .
cd / && rm -rf "$B/dock"
`
	case apitypes.BackupLibSQL:
		run = libSQLScripts + watched(libSQLAsk) + `$R backup ` + backupFlags + ` --stdin-filename ` + strings.TrimPrefix(LibSQLFile, "/") + ` --stdin-from-command -- $DB perl /tmp/dock-libsql-dump.pl
` + unwatched
	case apitypes.BackupVolume:
		run = `cd ` + VolumesPath + `
$R backup ` + backupFlags + ` .
`
	default:
		return "", fmt.Errorf("unknown backup kind %q", kind)
	}
	return prelude + run + forget + retention, nil
}

// BackupAllScript is BackupScript for a shared database, a Postgres or a
// MySQL: a dump of each database in the server, which RestoreScript loads
// into a new one.
func BackupAllScript(kind apitypes.BackupKind) string {
	dump := pgAllDump
	if kind == apitypes.BackupMySQL {
		dump = mysqlAllDump
	}
	return prelude + dump + `$R backup ` + backupFlags + ` .
cd /
` + forget + retention
}

// Restic names of the control plane's own backups (ADR 0021).
const (
	// ControlPlaneTag tags every control plane snapshot.
	ControlPlaneTag = "dock-control-plane"
	// ControlPlaneFile is the archive's file name inside a snapshot:
	// `restic dump --tag dock-control-plane latest /dock-control-plane.tar`.
	ControlPlaneFile = "dock-control-plane.tar"
)

// ControlPlaneScript is the job script of a control plane backup: the
// archive (internal/cpbackup) arrives on stdin and is stored as one file,
// then retention runs as for services. It runs in the restic image.
func ControlPlaneScript() string {
	return prelude + `$R backup ` + backupFlags + ` --stdin --stdin-filename ` + ControlPlaneFile + `
` + retention
}

// ControlPlaneEnv is the job environment for a control plane backup into
// repo with retention ret.
func ControlPlaneEnv(repo Repo, ret Retention) map[string]string {
	env := repo.Env()
	env["DOCK_TAG"] = ControlPlaneTag
	env["DOCK_KEEP_DAILY"] = strconv.Itoa(ret.Daily)
	env["DOCK_KEEP_WEEKLY"] = strconv.Itoa(ret.Weekly)
	env["DOCK_KEEP_MONTHLY"] = strconv.Itoa(ret.Monthly)
	return env
}

// BackupEnv is the job environment for backing up src into repo with
// retention ret; manual tags the snapshot as a manual backup's
// (ManualTag). A caller sets DOCK_FORGET on it for base backups to
// remove along (BaseEnv).
func BackupEnv(src Source, repo Repo, ret Retention, manual bool) map[string]string {
	env := repo.Env()
	env["DOCK_TAG"] = Tag(src.ServiceID)
	env["DOCK_MANUAL_TAG"] = ManualTag(src.ServiceID)
	if manual {
		env["DOCK_SNAPSHOT_TAG"] = ManualTag(src.ServiceID)
	}
	env["DOCK_KEEP_DAILY"] = strconv.Itoa(ret.Daily)
	env["DOCK_KEEP_WEEKLY"] = strconv.Itoa(ret.Weekly)
	env["DOCK_KEEP_MONTHLY"] = strconv.Itoa(ret.Monthly)
	maps.Copy(env, dbEnv(src))
	return env
}

func dbEnv(src Source) map[string]string {
	switch src.Kind {
	case apitypes.BackupPostgres:
		return map[string]string{
			"PGHOST": src.Host, "PGPORT": strconv.Itoa(src.Port), "PGUSER": src.User,
			"PGPASSWORD": src.Password, "PGDATABASE": src.Database,
		}
	case apitypes.BackupRedis:
		return map[string]string{"DOCK_DB_HOST": src.Host, "DOCK_DB_PORT": strconv.Itoa(src.Port), "REDISCLI_AUTH": src.Password}
	case apitypes.BackupMySQL:
		return map[string]string{"DOCK_DB_HOST": src.Host, "DOCK_DB_PORT": strconv.Itoa(src.Port), "MYSQL_PWD": src.Password}
	case apitypes.BackupMongoDB:
		return map[string]string{"DOCK_DB_HOST": src.Host, "DOCK_DB_PORT": strconv.Itoa(src.Port), "DOCK_DB_USER": src.User, MongoPassword: src.Password}
	case apitypes.BackupClickHouse:
		return map[string]string{"CLICKHOUSE_HOST": src.Host, "CLICKHOUSE_USER": src.User, "CLICKHOUSE_PASSWORD": src.Password}
	case apitypes.BackupLibSQL:
		return map[string]string{"DOCK_DB_HOST": src.Host, "DOCK_DB_PORT": strconv.Itoa(src.Port), LibSQLToken: src.Password}
	default:
		return nil
	}
}

// RestoreScript is the job script that restores a snapshot (DOCK_SNAPSHOT)
// into a new service: pg_restore into the running new Postgres, the dump
// into the running new MySQL or MariaDB, mongorestore into the running new
// MongoDB (every database but admin and config, whose users and settings
// are the new server's own), the files of a ClickHouse BACKUP into the
// new, running ClickHouse's volume (mounted at its own path), which then
// RESTOREs them, the SQL dump into the new, running libSQL server, or
// the
// RDB as the AOF base of the new Redis's volume, mounted at dataDir, before
// it first starts (Redis with appendonly ignores a plain dump.rdb then).
func RestoreScript(kind apitypes.BackupKind, dataDir string) (string, error) {
	dump := `$R dump --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" `
	switch kind {
	case apitypes.BackupPostgres:
		return prelude + PostgresQuiet + `FILES="$($R ls --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" /)"
case "$FILES" in
*/` + pgAllRoles + `*)
` + pgAllLoad + `;;
*)
` + dump + PostgresFile + ` | ` + pgUnpack + `;;
esac
`, nil
	case apitypes.BackupMySQL:
		return prelude + mysqlTools + `FILES="$($R ls --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" /)"
case "$FILES" in
*/` + mysqlAllNames + `*)
` + mysqlAllLoad + `;;
*)
` + dump + MySQLFile + ` | $CLIENT $AT ;;
esac
`, nil
	case apitypes.BackupMongoDB:
		return prelude + mongoReady + mongoAuth + dump + MongoFile + ` | mongorestore $AT --username="$DOCK_DB_USER" --archive --nsExclude='admin.*' --nsExclude='config.*' --stopOnError
`, nil
	case apitypes.BackupClickHouse:
		return prelude + `B=` + ClickHouseBackups + `
rm -rf "$B/dock-restore"
trap 'rm -rf "$B/dock-restore"' EXIT
mkdir -p "$B/dock-restore"
$R restore --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" --target "$B/dock-restore" >/dev/null
chown -R clickhouse:clickhouse "$B"
` + clickHouseReady + clickHouseClient + ` "RESTORE ` + clickHouseAll + ` FROM File('dock-restore/')" >/dev/null
`, nil
	case apitypes.BackupLibSQL:
		return prelude + libSQLScripts + dump + LibSQLFile + ` | perl /tmp/dock-libsql-load.pl
`, nil
	case apitypes.BackupRedis:
		dir := dataDir + "/appendonlydir"
		return prelude + `mkdir -p ` + dir + `
` + dump + RedisFile + ` > ` + dir + `/appendonly.aof.1.base.rdb
printf 'file appendonly.aof.1.base.rdb seq 1 type b\n' > ` + dir + `/appendonly.aof.manifest
`, nil
	default:
		return "", fmt.Errorf("%s backups can't be restored into a new service", kind)
	}
}

// VolumeRestoreScript is the job script that restores a volume backup
// (DOCK_SNAPSHOT) into a service's volumes, mounted under VolumesPath by
// name as for the backup (ADR 0095). It restores exactly the volumes the
// backup holds: each is emptied, then filled. A volume the backup holds
// that isn't mounted stops it before anything is touched; a mounted one
// the backup doesn't hold (added since) is left as it is, and the log
// says so. A backup of VolumesPath's "." holds each volume as a folder
// at its root. It runs in the restic image.
const VolumeRestoreScript = prelude + `names="$($R ls --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" / | sed -n 's|^/\([^/]*\)$|\1|p' | tr '\n' ' ')"
[ -n "$names" ] || { echo "dock: the backup holds no volumes, so nothing was restored" >&2; exit 1; }
for v in $names; do
  [ -d "` + VolumesPath + `/$v" ] || { echo "dock: the backup holds the volume $v, which the service no longer has; add a volume named $v back and restore again. Nothing was changed." >&2; exit 1; }
done
for d in ` + VolumesPath + `/*/; do
  v="$(basename "$d")"
  case " $names " in *" $v "*) ;; *) echo "dock: the volume $v isn't in the backup (added since) and is left as it is" ;; esac
done
for v in $names; do
  find "` + VolumesPath + `/$v" -mindepth 1 -delete
done
$R restore --retry-lock ` + RetryLock + ` "$DOCK_SNAPSHOT" --target ` + VolumesPath + `
echo "dock: restored $names"
`

// RestoredVolumes are the volumes that VolumeRestoreScript says it
// restored, from its output.
func RestoredVolumes(output string) []string {
	_, names, _ := strings.Cut(output, "\ndock: restored ")
	names, _, _ = strings.Cut(names, "\n")
	return strings.Fields(names)
}

// RestoreEnv is the job environment for restoring snapshot from repo into
// target (the new service; redis writes its volume instead).
func RestoreEnv(snapshot string, target Source, repo Repo) map[string]string {
	env := repo.Env()
	env["DOCK_SNAPSHOT"] = snapshot
	maps.Copy(env, dbEnv(target))
	return env
}

// InstallScript copies the restic binary of the restic image into the
// volume mounted at BinDir (read-write for this job only).
const InstallScript = `set -eu
cp /usr/bin/restic ` + BinDir + `/restic.tmp
mv ` + BinDir + `/restic.tmp ` + BinDir + `/restic
`

// Result is what a backup's output says.
type Result struct {
	SnapshotID string
	// Bytes is the size of what was backed up (the dump, or the files).
	Bytes int64
	// Kept are the service's snapshot IDs left after retention; nil if
	// they couldn't be listed.
	Kept []string
	// NotBackedUp are the databases the snapshot lacks (Named).
	NotBackedUp string
}

type summary struct {
	MessageType string `json:"message_type"`
	SnapshotID  string `json:"snapshot_id"`
	TotalBytes  int64  `json:"total_bytes_processed"`
}

// ParseBackup reads a backup job's output: restic's summary line and the
// snapshot list after SnapshotsMarker.
func ParseBackup(output string) (Result, error) {
	res := Result{NotBackedUp: Named(output, NotBackedUp)}
	afterMarker := false
	sc := bufio.NewScanner(strings.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == SnapshotsMarker:
			afterMarker, res.Kept = true, nil
		case strings.HasPrefix(line, `{"message_type":"summary"`):
			var s summary
			if json.Unmarshal([]byte(line), &s) == nil && s.SnapshotID != "" {
				res.SnapshotID, res.Bytes = s.SnapshotID, s.TotalBytes
			}
		case afterMarker && strings.HasPrefix(line, "["):
			var snaps []struct {
				ID string `json:"id"`
			}
			if json.Unmarshal([]byte(line), &snaps) == nil {
				res.Kept = make([]string, 0, len(snaps))
				for _, s := range snaps {
					res.Kept = append(res.Kept, s.ID)
				}
			}
		}
	}
	if res.SnapshotID == "" {
		return res, errors.New("the backup didn't finish, so nothing was saved; its log shows why")
	}
	return res, nil
}

// ErrorText picks the lines of a failed job's output worth showing: the
// last few that aren't JSON progress, at most 2 KB.
func ErrorText(output string) string {
	var keep []string
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") || line == SnapshotsMarker {
			continue
		}
		keep = append(keep, line)
	}
	if len(keep) > 6 {
		keep = keep[len(keep)-6:]
	}
	s := strings.Join(keep, "; ")
	if len(s) > 2048 {
		s = s[len(s)-2048:]
	}
	return s
}

// NextDue is when a daily backup at hour (in loc) is next due: the latest
// occurrence of hour at or before now if nothing happened since (since:
// the last scheduled attempt, or when the service was created), else the
// next occurrence. A result at or before now means "due now".
func NextDue(hour int, since, now time.Time, loc *time.Location) time.Time {
	n := now.In(loc)
	at := time.Date(n.Year(), n.Month(), n.Day(), hour, 0, 0, 0, loc)
	if at.After(n) {
		at = at.AddDate(0, 0, -1)
	}
	if since.Before(at) {
		return at
	}
	return at.AddDate(0, 0, 1)
}

// Moving backups to another repository (ADR 0039): restic copy from each
// source repository into the target, then one check and listing of the
// target, then each source emptied.

// MoveMarker precedes a snapshot listing in a move job's output.
const MoveMarker = "dock-move-snapshots:"

const listSnapshots = `echo ` + MoveMarker + `
$R snapshots --json --retry-lock ` + RetryLock + ` | grep -oE '"(original|id)":"[0-9a-f]{64}"' || true
`

// CopyScript copies every snapshot of the repository RESTIC_FROM_REPOSITORY
// (password RESTIC_FROM_PASSWORD) into the target (the job's repository),
// creating the target with the source's chunking parameters if it doesn't
// exist, so their data deduplicates, then lists the source (ParseMoved).
// Snapshots already copied are skipped. It runs in the restic image.
const CopyScript = prelude + `target=$rc
reach "$RESTIC_FROM_REPOSITORY" "$RESTIC_FROM_PASSWORD" "${DOCK_FROM_STORAGE:-}"
unstale "$RESTIC_FROM_REPOSITORY" "$RESTIC_FROM_PASSWORD"
if [ "$target" = 0 ]; then
  to_id=$($R cat config --no-lock </dev/null | grep '"id"')
  from_id=$(RESTIC_REPOSITORY="$RESTIC_FROM_REPOSITORY" RESTIC_PASSWORD="$RESTIC_FROM_PASSWORD" $R cat config --no-lock </dev/null | grep '"id"')
  if [ "$to_id" = "$from_id" ]; then
    echo "dock: the folder to move to holds the backup repository the backups are in now (another connection to the same place); pick another folder" >&2
    exit 1
  fi
fi
if [ "$target" != 0 ]; then
  $R init --from-repo "$RESTIC_FROM_REPOSITORY" --copy-chunker-params >/dev/null
fi
$R copy --retry-lock ` + RetryLock + ` --from-repo "$RESTIC_FROM_REPOSITORY"
export RESTIC_REPOSITORY="$RESTIC_FROM_REPOSITORY" RESTIC_PASSWORD="$RESTIC_FROM_PASSWORD"
` + listSnapshots

// CheckScript checks the target's structure and lists its snapshots
// (ParseMoved).
const CheckScript = prelude + `$R check --retry-lock ` + RetryLock + ` >&2
` + listSnapshots

// VerifySubset is how much of a repository's pack data the weekly check
// reads back and re-hashes (ADR 0096): a random sample of a fixed size,
// so the cost stays the same as a repository grows, and a repository
// smaller than it is read in full.
const VerifySubset = "1G"

// VerifyScript is the weekly repository check (ADR 0096): the whole
// structure and VerifySubset of the data. restic's check takes an
// exclusive lock, so a backup meanwhile waits for it (RetryLock). It runs
// in the restic image.
const VerifyScript = prelude + `$R check --retry-lock ` + RetryLock + ` --read-data-subset=` + VerifySubset + `
`

// ClearLocalScript empties the local repository mounted at LocalPath,
// once its snapshots were copied elsewhere. The volume stays.
const ClearLocalScript = `set -eu
find ` + LocalPath + ` -mindepth 1 -delete
`

// CopyEnv is the job environment for copying from into to: to is the
// job's repository, from the source (the same password: Dock uses one for
// every repository; mounted at LocalPath when local). Two buckets share
// one set of keys (restic reads them from the same variables); a remote
// source is rclone's second remote.
func CopyEnv(from, to Repo) map[string]string {
	env := to.Env()
	env["RESTIC_FROM_REPOSITORY"] = LocalPath
	if !from.Local() {
		from.reach(env, "RESTIC_FROM_REPOSITORY", rcloneFromRemote)
		if from.Remote != nil {
			env["DOCK_FROM_STORAGE"] = from.URL
		}
	}
	env["RESTIC_FROM_PASSWORD"] = from.Password
	return env
}

// ParseMoved reads the snapshot listing of a move job (CopyScript's of
// the source, CheckScript's of the target): each snapshot's ID mapped to
// the snapshot it is a copy of (restic's "original"), or to itself. A
// target's copy of a source snapshot shares the source's value.
func ParseMoved(output string) (map[string]string, error) {
	_, list, ok := strings.Cut(output, MoveMarker)
	if !ok {
		return nil, errors.New("the job listed no snapshots")
	}
	out := map[string]string{}
	original := ""
	for line := range strings.Lines(list) {
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		val = strings.Trim(val, `"`)
		switch key {
		case `"original"`:
			original = val
		case `"id"`:
			out[val] = cmp.Or(original, val)
			original = ""
		}
	}
	return out, nil
}
