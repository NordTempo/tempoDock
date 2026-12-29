// Package dbtemplates is the catalog of the databases Dock makes from a
// template (ADR 0019): each one's image, start command, volume, generated
// variables and the port and login its backups and restores use. It is
// pure: core creates the services and runs their jobs.
package dbtemplates

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data/libsql"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/restic"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Template is a database template (ADR 0019): a regular service with a
// pinned image, a volume, generated credentials and small-server defaults.
// After creation it is an ordinary service; the template only drives health
// checks, backups, restores and data setup.
type Template struct {
	Name        apitypes.Template
	Title       string
	Description string

	License string
	Image   string

	Port int

	Health    node.HealthKind
	MountPath string
	MemoryMB  int

	Cmd string
	// OldCmds are the start commands it had before. A service made then
	// keeps its own, also when a project file names none.
	OldCmds []string

	Database apitypes.DatabaseSetting
	Backup   apitypes.BackupKind

	Vars    func(service, password string) map[string]string
	Exports []string
}

// CopyCmd is the start command of a new service made from one that has cmd:
// the template's own one when cmd is an older one of it.
func (t Template) CopyCmd(cmd string) string {
	if slices.Contains(t.OldCmds, cmd) {
		return t.Cmd
	}
	return cmd
}

// Volume is the name of a template database's one volume.
const Volume = "data"

// PostgresPort is the port the Postgres templates listen on.
const PostgresPort = 5432

// QueryStatsFlags load pg_stat_statements when they follow a Postgres
// start command, for the Data panel's query stats (ADR 0069).
const QueryStatsFlags = "-c shared_preload_libraries=pg_stat_statements -c pg_stat_statements.track_utility=off"

// All are the database templates by name. Each image is a tag that
// moves with its major or minor line (17-alpine, 8.4), pinned to the
// digest it pointed at when last bumped: the daily check follows the tag,
// new databases start on what it saw, and existing ones are offered
// Update (ADR 0074, amendment 2026-11-25).
var All = map[apitypes.Template]Template{
	apitypes.TemplatePostgres: postgresTemplate(apitypes.TemplatePostgres, "PostgreSQL", "PostgreSQL 17, tuned for 512 MB",
		"postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"),
	// pgvector is Postgres with the vector extension, for apps that store
	// embeddings (ADR 0083). Its backups and restores run in its own
	// image, so a restore has the extension too.
	apitypes.TemplatePgvector: postgresTemplate(apitypes.TemplatePgvector, "PostgreSQL with pgvector", "PostgreSQL 17 with the vector extension, tuned for 512 MB",
		"pgvector/pgvector:pg17@sha256:b513c48566e4777cd3370451400000c78eda6a08131d68f4c31d4a76f27bd8fd"),
	apitypes.TemplateRedis: redisTemplate(apitypes.TemplateRedis, "Redis", "AGPL-3.0", "Redis 8 with append-only persistence, 200 MB of data",
		"redis:8-alpine@sha256:5af80107c1eeecb484a2269b80a26d12bfa6521787da4663bd9f19f60a163483", "redis-server"),

	apitypes.TemplateValkey: redisTemplate(apitypes.TemplateValkey, "Valkey", "BSD-3-Clause", "Valkey 9 (Redis compatible) with append-only persistence, 200 MB of data",
		"valkey/valkey:9-alpine@sha256:c8e2d17498838af5d91e12eb7c11220b3434a7b7131a333e3af52ad5e0b80882", "valkey-server"),
	apitypes.TemplateMySQL: mysqlTemplate(apitypes.TemplateMySQL, "MySQL", "GPL-2.0", "MySQL 8.4 LTS, tuned for 768 MB",
		"mysql:8.4@sha256:8c233bad33d520a7aae1c1e619c3a9775f4a1ba2d463d692fada04ec7f40be00", "mysqld", "MYSQL", 768),
	apitypes.TemplateMariaDB: mysqlTemplate(apitypes.TemplateMariaDB, "MariaDB", "GPL-2.0", "MariaDB 11.8 LTS, tuned for 512 MB",
		"mariadb:11.8@sha256:e1d5495f445654134f226f55a41ce0da227116f6f27f283101f405c794d841fc", "mariadbd", "MARIADB", 512),
	apitypes.TemplateMongoDB: mongoTemplate("mongo:8.0@sha256:479e85ced54ffb8a40dade1dcde2da2a9ae858515b9415e9cc54bfb8f0575d01"),
	apitypes.TemplateClickHouse: clickHouseTemplate(
		"clickhouse/clickhouse-server:26.8-alpine@sha256:4407ee257afa2602534d75536d29765f79e03297ce428d119ad0bbd8a87bdcfc"),
	apitypes.TemplateLibSQL: libSQLTemplate(
		"ghcr.io/tursodatabase/libsql-server:v0.24.33@sha256:f8ca0134cdded747793888e48591aece07647d9d598d3ac229aabfa93159ca88"),
}

func postgresTemplate(name apitypes.Template, title, description, image string) Template {
	const cmd = "exec docker-entrypoint.sh postgres -c shared_buffers=128MB -c effective_cache_size=384MB" +
		" -c work_mem=4MB -c maintenance_work_mem=64MB -c max_connections=50 -c random_page_cost=1.1"
	return Template{
		Name: name, Title: title, License: "PostgreSQL", Description: description, Image: image,
		Port:      PostgresPort,
		Health:    node.HealthPostgres,
		MountPath: "/var/lib/postgresql/data",
		MemoryMB:  512,
		// QueryStatsFlags: pg_stat_statements for the Data panel's Health
		// tab (ADR 0069); Dock creates the extension once the release is
		// active (afterActive).
		Cmd:      cmd + " " + QueryStatsFlags,
		OldCmds:  []string{cmd},
		Database: apitypes.DatabasePostgres,
		Backup:   apitypes.BackupPostgres,
		Vars: func(svc, password string) map[string]string {
			return map[string]string{
				"POSTGRES_USER":     "postgres",
				"POSTGRES_PASSWORD": password,
				"POSTGRES_DB":       "app",
				"DATABASE_URL": fmt.Sprintf("postgresql://${{%[1]s.POSTGRES_USER}}:${{%[1]s.POSTGRES_PASSWORD}}@%[1]s:%[2]d/${{%[1]s.POSTGRES_DB}}",
					svc, PostgresPort),
			}
		},
		Exports: []string{"DATABASE_URL"},
	}
}

func redisTemplate(name apitypes.Template, title, license, description, image, server string) Template {
	return Template{
		Name: name, Title: title, License: license, Description: description, Image: image,
		Port:      6379,
		MountPath: "/data",
		MemoryMB:  256,

		Cmd: `exec docker-entrypoint.sh ` + server + ` --requirepass "$REDIS_PASSWORD" --appendonly yes` +
			" --maxmemory 200mb --maxmemory-policy noeviction",
		Backup:   apitypes.BackupRedis,
		Database: apitypes.DatabaseRedis,
		Vars: func(svc, password string) map[string]string {
			return map[string]string{
				"REDIS_PASSWORD": password,
				"REDIS_URL":      fmt.Sprintf("redis://default:${{%s.REDIS_PASSWORD}}@%s:6379", svc, svc),
			}
		},
		Exports: []string{"REDIS_URL"},
	}
}

func mysqlTemplate(name apitypes.Template, title, license, description, image, server, prefix string, memoryMB int) Template {
	return Template{
		Name: name, Title: title, License: license, Description: description, Image: image,
		Port:      3306,
		MountPath: "/var/lib/mysql",
		MemoryMB:  memoryMB,
		Cmd:       "exec docker-entrypoint.sh " + server + " --innodb-buffer-pool-size=128M --max-connections=50",
		Database:  apitypes.DatabaseMySQL,
		Backup:    apitypes.BackupMySQL,
		Vars: func(svc, password string) map[string]string {
			return map[string]string{
				prefix + "_ROOT_PASSWORD": password,
				prefix + "_DATABASE":      "app",
				"DATABASE_URL": fmt.Sprintf("mysql://root:${{%[1]s.%[2]s_ROOT_PASSWORD}}@%[1]s:3306/${{%[1]s.%[2]s_DATABASE}}",
					svc, prefix),
			}
		},
		Exports: []string{"DATABASE_URL"},
	}
}

// MongoPort is the port the MongoDB template listens on.
const MongoPort = 27017

// MongoCmd starts the MongoDB template's image. On a new volume its
// entrypoint first runs a temporary server and goes on when that one's lock
// file is empty, with its port maybe still taken; here it goes on once the
// temporary server is gone.
const MongoCmd = `exec bash -c 'mongod() { command mongod "$@"; ` +
	`if [ "${!#}" = --shutdown ]; then while ps "$(<"$pidfile")" >/dev/null; do sleep 0.1; done; fi; }; ` +
	`export -f mongod; exec docker-entrypoint.sh mongod --wiredTigerCacheSizeGB 0.25'`

// mongoTemplate is the MongoDB template (ADR 0110) running image, the
// official one: its entrypoint creates the root user from the
// MONGO_INITDB_ROOT_* variables on a new volume and then turns
// authentication on. The WiredTiger cache is held to 256 MB, its smallest,
// of a 512 MB limit: by default it takes half the memory it sees less a
// gigabyte. Apps connect as root to the app database; backups dump every
// database with mongodump, which the image has. The Data panel is set up
// once it runs, as for the other templates.
func mongoTemplate(image string) Template {
	return Template{
		Name: apitypes.TemplateMongoDB, Title: "MongoDB", License: "SSPL-1.0", Image: image,
		Description: "MongoDB 8.0 with a 256 MB cache, tuned for 512 MB",
		Port:        MongoPort,
		MountPath:   "/data/db",
		MemoryMB:    512,
		Cmd:         MongoCmd,
		OldCmds:     []string{"exec docker-entrypoint.sh mongod --wiredTigerCacheSizeGB 0.25"},
		Backup:      apitypes.BackupMongoDB,
		Database:    apitypes.DatabaseMongoDB,
		Vars: func(svc, password string) map[string]string {
			return map[string]string{
				"MONGO_INITDB_ROOT_USERNAME": "root",
				"MONGO_INITDB_ROOT_PASSWORD": password,
				"MONGODB_URI": fmt.Sprintf("mongodb://${{%[1]s.MONGO_INITDB_ROOT_USERNAME}}:${{%[1]s.MONGO_INITDB_ROOT_PASSWORD}}@%[1]s:%[2]d/app?authSource=admin",
					svc, MongoPort),
			}
		},
		Exports: []string{"MONGODB_URI"},
	}
}

// MongoRoot is the root login in a MongoDB service's variables.
func MongoRoot(env map[string]string) (user, password string) {
	return cmp.Or(env["MONGO_INITDB_ROOT_USERNAME"], "root"), env["MONGO_INITDB_ROOT_PASSWORD"]
}

// ClickHousePort is the ClickHouse template's HTTP port.
const ClickHousePort = 8123

// clickHouseConfig is what the ClickHouse template adds to the image's
// configuration: logs on the console only, none of the system log tables
// that fill the disk on their own (metrics, traces, text logs; query_log
// stays, for a week), and BACKUP allowed into restic.ClickHouseBackups.
const clickHouseConfig = `<clickhouse>` +
	`<logger><level>warning</level><log remove="1"/><errorlog remove="1"/><console>1</console></logger>` +
	`<trace_log remove="1"/><metric_log remove="1"/><asynchronous_metric_log remove="1"/><text_log remove="1"/>` +
	`<processors_profile_log remove="1"/><background_schedule_pool_log remove="1"/><error_log remove="1"/>` +
	`<part_log remove="1"/><query_metric_log remove="1"/><latency_log remove="1"/>` +
	`<query_log><ttl>event_date + INTERVAL 7 DAY DELETE</ttl></query_log>` +
	`<backups><allowed_path>` + restic.ClickHouseBackups + `/</allowed_path></backups>` +
	`</clickhouse>`

// clickHouseTemplate is the ClickHouse template running image, the
// vendor's: its entrypoint sets the password of CLICKHOUSE_USER and
// creates CLICKHOUSE_DB on a new volume, and with access management on
// that user can create users and grants. The start command writes
// clickHouseConfig next to the image's configuration. Apps connect over
// HTTP (8123), which every ClickHouse client speaks; backups and restores
// use the native port. Idle, a new server holds about 170 MB.
func clickHouseTemplate(image string) Template {
	return Template{
		Name: apitypes.TemplateClickHouse, Title: "ClickHouse", License: "Apache-2.0", Image: image,
		Description: "ClickHouse 26.8 LTS, the column store for analytics, tuned for 1 GB",
		Port:        ClickHousePort,
		Database:    apitypes.DatabaseClickHouse,
		MountPath:   "/var/lib/clickhouse",
		MemoryMB:    1024,
		Cmd:         `printf '%s' '` + clickHouseConfig + `' > /etc/clickhouse-server/config.d/dock.xml && exec /entrypoint.sh`,
		Backup:      apitypes.BackupClickHouse,
		Vars: func(svc, password string) map[string]string {
			return map[string]string{
				"CLICKHOUSE_USER":                      "default",
				"CLICKHOUSE_PASSWORD":                  password,
				"CLICKHOUSE_DB":                        "app",
				"CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT": "1",
				"CLICKHOUSE_URL": fmt.Sprintf("http://${{%[1]s.CLICKHOUSE_USER}}:${{%[1]s.CLICKHOUSE_PASSWORD}}@%[1]s:%[2]d/${{%[1]s.CLICKHOUSE_DB}}",
					svc, ClickHousePort),
			}
		},
		Exports: []string{"CLICKHOUSE_URL"},
	}
}

// ClickHouseUser is the login in a ClickHouse service's variables.
func ClickHouseUser(env map[string]string) (user, password string) {
	return cmp.Or(env["CLICKHOUSE_USER"], "default"), env["CLICKHOUSE_PASSWORD"]
}

// LibSQLPort is the port the libSQL template listens on.
const LibSQLPort = 8080

// libSQLTemplate is the libSQL server (sqld) template running image, the
// project's own, standalone: one database, no gRPC port for replicas.
// Its clients log in with a JWT only, so the generated password seeds an
// Ed25519 key, which Dock keeps (LIBSQL_SIGNING_KEY) to sign the Data
// panel's tokens: the server gets its public half (SQLD_AUTH_JWT_KEY),
// apps a token with full access (LIBSQL_AUTH_TOKEN). The start command
// runs as the image's sqld user, in /var/lib/sqld.
func libSQLTemplate(image string) Template {
	return Template{
		Name: apitypes.TemplateLibSQL, Title: "libSQL", License: "MIT", Image: image,
		Description: "libSQL server 0.24, SQLite over HTTP, tuned for 256 MB",
		Port:        LibSQLPort,
		MountPath:   "/var/lib/sqld",
		MemoryMB:    256,
		Cmd:         fmt.Sprintf("exec /bin/sqld --db-path iku.db --http-listen-addr 0.0.0.0:%d --no-welcome", LibSQLPort),
		Database:    apitypes.DatabaseLibSQL,
		Backup:      apitypes.BackupLibSQL,
		Vars: func(svc, password string) map[string]string {
			key := libsql.SigningKey(password)
			public, _ := libsql.PublicKey(key)
			token, _ := libsql.Token(key, false)
			return map[string]string{
				"LIBSQL_SIGNING_KEY": key,
				"SQLD_AUTH_JWT_KEY":  public,
				"LIBSQL_AUTH_TOKEN":  token,
				"LIBSQL_URL":         fmt.Sprintf("http://%s:%d", svc, LibSQLPort),
			}
		},
		Exports: []string{"LIBSQL_URL", "LIBSQL_AUTH_TOKEN"},
	}
}

// MySQLRootPassword is the root password in a MySQL or MariaDB service's
// variables.
func MySQLRootPassword(env map[string]string) string {
	return cmp.Or(env["MYSQL_ROOT_PASSWORD"], env["MARIADB_ROOT_PASSWORD"])
}

// Of is the template s was made from; false when it wasn't made from one.
func Of(s store.Service) (Template, bool) {
	t, ok := All[apitypes.Template(s.Template)]
	return t, ok
}

// JobImage is the image a template database's backup and restore jobs
// run in: the template's pinned image (its pg_dump or redis-cli), never
// the service's active image. Jobs carry the install's repository
// password and S3 credentials, and anyone with deploy on the environment
// can deploy any image to the service, so that image must not run with
// them (ADR 0019, amendment).
func JobImage(s store.Service) string {
	t, _ := Of(s)
	return t.Image
}

// Names lists the templates' names for a message, sorted.
func Names() string {
	names := make([]string, 0, len(All))
	for name := range All {
		names = append(names, string(name))
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
