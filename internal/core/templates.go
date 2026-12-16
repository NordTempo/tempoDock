package core

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/backup"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// dbTemplate is a database template (ADR 0019): a regular service with a
// pinned image, a volume, generated credentials and small-server defaults.
// After creation it is an ordinary service; the template only drives health
// checks, backups, restores and data setup.
type dbTemplate struct {
	name        apitypes.Template
	title       string
	description string

	license string
	image   string

	port int

	health    node.HealthKind
	mountPath string
	memoryMB  int

	cmd string

	database apitypes.DatabaseSetting
	backup   apitypes.BackupKind

	vars    func(service, password string) map[string]string
	exports []string
}

const templateVolume = "data"

// templates are the database templates by name. Each image is a tag that
// moves with its major or minor line (17-alpine, 8.4), pinned to the
// digest it pointed at when last bumped: the daily check follows the tag,
// new databases start on what it saw, and existing ones are offered
// Update (ADR 0074, amendment 2026-11-25).
var templates = map[apitypes.Template]dbTemplate{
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

func postgresTemplate(name apitypes.Template, title, description, image string) dbTemplate {
	return dbTemplate{
		name: name, title: title, license: "PostgreSQL", description: description, image: image,
		port:      defaultPostgresPort,
		health:    node.HealthPostgres,
		mountPath: "/var/lib/postgresql/data",
		memoryMB:  512,
		// queryStatsFlags: pg_stat_statements for the Data panel's Health
		// tab (ADR 0069); Dock creates the extension once the release is
		// active (afterActive).
		cmd: "exec docker-entrypoint.sh postgres -c shared_buffers=128MB -c effective_cache_size=384MB" +
			" -c work_mem=4MB -c maintenance_work_mem=64MB -c max_connections=50 -c random_page_cost=1.1 " + queryStatsFlags,
		database: apitypes.DatabasePostgres,
		backup:   apitypes.BackupPostgres,
		vars: func(svc, password string) map[string]string {
			return map[string]string{
				"POSTGRES_USER":     "postgres",
				"POSTGRES_PASSWORD": password,
				"POSTGRES_DB":       "app",
				"DATABASE_URL": fmt.Sprintf("postgresql://${{%[1]s.POSTGRES_USER}}:${{%[1]s.POSTGRES_PASSWORD}}@%[1]s:%[2]d/${{%[1]s.POSTGRES_DB}}",
					svc, defaultPostgresPort),
			}
		},
		exports: []string{"DATABASE_URL"},
	}
}

func redisTemplate(name apitypes.Template, title, license, description, image, server string) dbTemplate {
	return dbTemplate{
		name: name, title: title, license: license, description: description, image: image,
		port:      6379,
		mountPath: "/data",
		memoryMB:  256,

		cmd: `exec docker-entrypoint.sh ` + server + ` --requirepass "$REDIS_PASSWORD" --appendonly yes` +
			" --maxmemory 200mb --maxmemory-policy noeviction",
		backup:   apitypes.BackupRedis,
		database: apitypes.DatabaseRedis,
		vars: func(svc, password string) map[string]string {
			return map[string]string{
				"REDIS_PASSWORD": password,
				"REDIS_URL":      fmt.Sprintf("redis://default:${{%s.REDIS_PASSWORD}}@%s:6379", svc, svc),
			}
		},
		exports: []string{"REDIS_URL"},
	}
}

func mysqlTemplate(name apitypes.Template, title, license, description, image, server, prefix string, memoryMB int) dbTemplate {
	return dbTemplate{
		name: name, title: title, license: license, description: description, image: image,
		port:      3306,
		mountPath: "/var/lib/mysql",
		memoryMB:  memoryMB,
		cmd:       "exec docker-entrypoint.sh " + server + " --innodb-buffer-pool-size=128M --max-connections=50",
		database:  apitypes.DatabaseMySQL,
		backup:    apitypes.BackupMySQL,
		vars: func(svc, password string) map[string]string {
			return map[string]string{
				prefix + "_ROOT_PASSWORD": password,
				prefix + "_DATABASE":      "app",
				"DATABASE_URL": fmt.Sprintf("mysql://root:${{%[1]s.%[2]s_ROOT_PASSWORD}}@%[1]s:3306/${{%[1]s.%[2]s_DATABASE}}",
					svc, prefix),
			}
		},
		exports: []string{"DATABASE_URL"},
	}
}

const mongoPort = 27017

// mongoTemplate is the MongoDB template (ADR 0110) running image, the
// official one: its entrypoint creates the root user from the
// MONGO_INITDB_ROOT_* variables on a new volume and then turns
// authentication on. The WiredTiger cache is held to 256 MB, its smallest,
// of a 512 MB limit: by default it takes half the memory it sees less a
// gigabyte. Apps connect as root to the app database; backups dump every
// database with mongodump, which the image has. The Data panel is set up
// once it runs, as for the other templates.
func mongoTemplate(image string) dbTemplate {
	return dbTemplate{
		name: apitypes.TemplateMongoDB, title: "MongoDB", license: "SSPL-1.0", image: image,
		description: "MongoDB 8.0 with a 256 MB cache, tuned for 512 MB",
		port:        mongoPort,
		mountPath:   "/data/db",
		memoryMB:    512,
		cmd:         "exec docker-entrypoint.sh mongod --wiredTigerCacheSizeGB 0.25",
		backup:      apitypes.BackupMongoDB,
		database:    apitypes.DatabaseMongoDB,
		vars: func(svc, password string) map[string]string {
			return map[string]string{
				"MONGO_INITDB_ROOT_USERNAME": "root",
				"MONGO_INITDB_ROOT_PASSWORD": password,
				"MONGODB_URI": fmt.Sprintf("mongodb://${{%[1]s.MONGO_INITDB_ROOT_USERNAME}}:${{%[1]s.MONGO_INITDB_ROOT_PASSWORD}}@%[1]s:%[2]d/app?authSource=admin",
					svc, mongoPort),
			}
		},
		exports: []string{"MONGODB_URI"},
	}
}

func mongoRoot(env map[string]string) (user, password string) {
	return cmp.Or(env["MONGO_INITDB_ROOT_USERNAME"], "root"), env["MONGO_INITDB_ROOT_PASSWORD"]
}

const clickHousePort = 8123

// clickHouseConfig is what the ClickHouse template adds to the image's
// configuration: logs on the console only, none of the system log tables
// that fill the disk on their own (metrics, traces, text logs; query_log
// stays, for a week), and BACKUP allowed into backup.ClickHouseBackups.
const clickHouseConfig = `<clickhouse>` +
	`<logger><level>warning</level><log remove="1"/><errorlog remove="1"/><console>1</console></logger>` +
	`<trace_log remove="1"/><metric_log remove="1"/><asynchronous_metric_log remove="1"/><text_log remove="1"/>` +
	`<processors_profile_log remove="1"/><background_schedule_pool_log remove="1"/><error_log remove="1"/>` +
	`<part_log remove="1"/><query_metric_log remove="1"/><latency_log remove="1"/>` +
	`<query_log><ttl>event_date + INTERVAL 7 DAY DELETE</ttl></query_log>` +
	`<backups><allowed_path>` + backup.ClickHouseBackups + `/</allowed_path></backups>` +
	`</clickhouse>`

// clickHouseTemplate is the ClickHouse template running image, the
// vendor's: its entrypoint sets the password of CLICKHOUSE_USER and
// creates CLICKHOUSE_DB on a new volume, and with access management on
// that user can create users and grants. The start command writes
// clickHouseConfig next to the image's configuration. Apps connect over
// HTTP (8123), which every ClickHouse client speaks; backups and restores
// use the native port. Idle, a new server holds about 170 MB.
func clickHouseTemplate(image string) dbTemplate {
	return dbTemplate{
		name: apitypes.TemplateClickHouse, title: "ClickHouse", license: "Apache-2.0", image: image,
		description: "ClickHouse 26.8 LTS, the column store for analytics, tuned for 1 GB",
		port:        clickHousePort,
		mountPath:   "/var/lib/clickhouse",
		memoryMB:    1024,
		cmd:         `printf '%s' '` + clickHouseConfig + `' > /etc/clickhouse-server/config.d/dock.xml && exec /entrypoint.sh`,
		backup:      apitypes.BackupClickHouse,
		vars: func(svc, password string) map[string]string {
			return map[string]string{
				"CLICKHOUSE_USER":                      "default",
				"CLICKHOUSE_PASSWORD":                  password,
				"CLICKHOUSE_DB":                        "app",
				"CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT": "1",
				"CLICKHOUSE_URL": fmt.Sprintf("http://${{%[1]s.CLICKHOUSE_USER}}:${{%[1]s.CLICKHOUSE_PASSWORD}}@%[1]s:%[2]d/${{%[1]s.CLICKHOUSE_DB}}",
					svc, clickHousePort),
			}
		},
		exports: []string{"CLICKHOUSE_URL"},
	}
}

func clickHouseUser(env map[string]string) (user, password string) {
	return cmp.Or(env["CLICKHOUSE_USER"], "default"), env["CLICKHOUSE_PASSWORD"]
}

const libSQLPort = 8080

// libSQLTemplate is the libSQL server (sqld) template running image, the
// project's own, standalone: one database, no gRPC port for replicas.
// Its clients log in with a JWT only, so the generated password seeds an
// Ed25519 key (libSQLKey): the server gets its public half
// (SQLD_AUTH_JWT_KEY), apps a token with full access (LIBSQL_AUTH_TOKEN).
// The start command runs as the image's sqld user, in /var/lib/sqld.
func libSQLTemplate(image string) dbTemplate {
	return dbTemplate{
		name: apitypes.TemplateLibSQL, title: "libSQL", license: "MIT", image: image,
		description: "libSQL server 0.24, SQLite over HTTP, tuned for 256 MB",
		port:        libSQLPort,
		mountPath:   "/var/lib/sqld",
		memoryMB:    256,
		cmd:         fmt.Sprintf("exec /bin/sqld --db-path iku.db --http-listen-addr 0.0.0.0:%d --no-welcome", libSQLPort),
		backup:      apitypes.BackupLibSQL,
		vars: func(svc, password string) map[string]string {
			public, token := libSQLKey(password)
			return map[string]string{
				"SQLD_AUTH_JWT_KEY": public,
				"LIBSQL_AUTH_TOKEN": token,
				"LIBSQL_URL":        fmt.Sprintf("http://%s:%d", svc, libSQLPort),
			}
		},
		exports: []string{"LIBSQL_URL", "LIBSQL_AUTH_TOKEN"},
	}
}

// libSQLKey derives a libSQL server's Ed25519 key from password and
// answers its public half, as the server reads it (URL-safe base64), and
// a token it signed: full access ("a": "rw"), no expiry, like a password.
func libSQLKey(password string) (public, token string) {
	seed := sha256.Sum256([]byte("dock libsql\x00" + password))
	key := ed25519.NewKeyFromSeed(seed[:])
	enc := base64.RawURLEncoding
	signed := enc.EncodeToString([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + enc.EncodeToString([]byte(`{"a":"rw"}`))
	pub, _ := key.Public().(ed25519.PublicKey)
	return enc.EncodeToString(pub), signed + "." + enc.EncodeToString(ed25519.Sign(key, []byte(signed)))
}

func templateOf(s store.Service) (dbTemplate, bool) {
	t, ok := templates[apitypes.Template(s.Template)]
	return t, ok
}

// ListTemplates lists the database templates.
func (c *Core) ListTemplates(context.Context, Actor) []apitypes.TemplateInfo {
	out := make([]apitypes.TemplateInfo, 0, len(templates))
	for _, name := range slices.Sorted(maps.Keys(templates)) {
		t := templates[name]
		out = append(out, apitypes.TemplateInfo{
			Name: t.name, Description: t.description, Image: t.image, MemoryMB: t.memoryMB,
			MountPath: t.mountPath, Exports: t.exports,
		})
	}
	return out
}

func newPassword() string { return rand.Text() + rand.Text()[:6] }

type templateOptions struct {
	noDeploy bool

	done func(ok bool)

	image string

	keep map[string]string

	marksFrom int64
}

func (c *Core) createFromTemplate(ctx context.Context, a Actor, es envScope, name string, t dbTemplate, opts templateOptions) (svcScope, error) {
	var ss svcScope
	image := opts.image
	if image == "" {
		image = c.templateImage(ctx, c.store.Queries, t)
	}
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		s, err := q.CreateService(ctx, store.CreateServiceParams{
			EnvironmentID: es.env.ID, Name: name, Image: image, StartCommand: t.cmd, MemoryMb: int64(t.memoryMB),
			SecurityHeaders: true, // as every new service (ADR 0107)
		})
		if store.IsUnique(err) {

			if held, gerr := q.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: es.env.ID, Name: name}); gerr == nil && held.ArchivedAt != nil {
				if opts.marksFrom != 0 {
					return conflict("service %q in %s is archived and still holds that name; restore under another name with `--as <name>`", name, es)
				}
				return conflict("service %q in %s is archived and still holds that name; pick another name", name, es)
			}
			return conflict("service %q already exists in %s", name, es)
		}
		if err != nil {
			return err
		}
		if err := q.SetServiceTemplate(ctx, store.SetServiceTemplateParams{Template: string(t.name), ID: s.ID}); err != nil {
			return err
		}
		s.Template = string(t.name)
		if t.database != "" {
			if s, err = q.SetServiceDatabaseSettings(ctx, store.SetServiceDatabaseSettingsParams{Database: string(t.database), ID: s.ID}); err != nil {
				return err
			}
		}
		ss = svcScope{es, s}
		if _, err := q.CreateVolume(ctx, store.CreateVolumeParams{
			ServiceID: s.ID, Name: templateVolume, MountPath: t.mountPath, Pending: true, DockerName: volumeName(ss, templateVolume),
		}); err != nil {
			return err
		}
		if opts.marksFrom != 0 {
			copied := store.CopySensitiveMarksParams{ToService: s.ID, FromService: opts.marksFrom}
			if err := q.CopySensitiveMarks(ctx, copied); err != nil {
				return err
			}
			if err := q.CopySensitiveKeys(ctx, store.CopySensitiveKeysParams(copied)); err != nil {
				return err
			}
		}
		vars := t.vars(name, newPassword())
		maps.Copy(vars, opts.keep)
		for _, k := range slices.Sorted(maps.Keys(vars)) {
			if err := c.stageSet(ctx, q, es.env.ID, &s.ID, k, vars[k]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ss, err
	}
	c.audit(ctx, a, "service.create", &es.project, &es.env, ss.String(),
		fmt.Sprintf("created service from the %s template (%s), with a volume and generated credentials", t.name, image))
	if opts.noDeploy {
		return ss, nil
	}
	return ss, c.deployTemplate(ctx, a, ss, opts.done)
}

func (c *Core) deployTemplate(ctx context.Context, a Actor, ss svcScope, done func(ok bool)) error {
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceImage, done: done})
	if err != nil {
		return errf(CodeOf(err), "created %s, but couldn't deploy it: %v. Deploy it once that's fixed: dock deploy -s %s", ss.svc.Name, err, ss.svc.Name)
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from image %s", rel.Number, rel.ImageRef))
	return nil
}

// afterActive runs a template's follow-up once one of its releases went
// active: Dock sets up data access for a template database (Postgres,
// Redis) that has none yet (ADR 0016: automatic for templates, since Dock
// owns the credentials), and for Postgres creates the query stats
// extension when the start command loads it and it doesn't exist yet
// (ADR 0069): one owner connection per activation, nothing when it
// exists.
//
// ctx is the deploy's, which ends when the deploy returns (deployRuns),
// so only the first attempt runs under it: the retries have the daemon's
// context. Under the deploy's they never ran, and a database that missed
// its first attempt stayed without data access.
func (c *Core) afterActive(ctx context.Context, ss svcScope) {
	t, ok := templateOf(ss.svc)
	if !ok || t.database == "" {
		return
	}
	_, err := c.store.GetDataAccess(ctx, ss.svc.ID)
	needSetup := store.IsNotFound(err)
	if err != nil && !needSetup {
		return
	}
	wantStats := t.database == apitypes.DatabasePostgres && loadsQueryStats(ss.svc.StartCommand)
	if !needSetup && !wantStats {
		return
	}
	ref := ServiceRef{ss.project.Name, ss.env.Name, ss.svc.Name}
	sys := System.InOrg(ss.project.OrgID)
	setup := func(ctx context.Context) error {
		if needSetup {
			if err := c.ensureDataAccess(ctx, ss); err != nil {
				return err
			}
			needSetup = false
		}
		if wantStats {
			_, err := c.EnableDataQueryStats(ctx, sys, ref)
			return err
		}
		return nil
	}
	if setup(ctx) == nil || ctx.Err() != nil {
		return
	}

	c.goCounted("setting up a template database", func() {
		ctx := c.ctx
		delay := setupRetryDelay
		for attempt := 2; ; attempt++ {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
			err := setup(ctx)
			if err == nil || ctx.Err() != nil {
				return
			}
			if attempt == setupAttempts {
				c.log.Warn("set up data access or query stats for template database", "service", ss.String(), "err", err)
				return
			}
			delay *= 2
		}
	})
}

func (c *Core) ensureDataAccess(ctx context.Context, ss svcScope) error {
	c.setupMu.Lock()
	defer c.setupMu.Unlock()
	if _, err := c.store.GetDataAccess(ctx, ss.svc.ID); !store.IsNotFound(err) {
		return err
	}
	_, err := c.SetupData(ctx, System.InOrg(ss.project.OrgID), ServiceRef{ss.project.Name, ss.env.Name, ss.svc.Name})
	return err
}

const setupAttempts = 5

var setupRetryDelay = time.Second

func templateNames() string {
	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, string(name))
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
