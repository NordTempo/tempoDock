package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/store"
)

// ListTemplates lists the database templates.
func (c *Core) ListTemplates(context.Context, Actor) []apitypes.TemplateInfo {
	out := make([]apitypes.TemplateInfo, 0, len(dbtemplates.All))
	for _, name := range slices.Sorted(maps.Keys(dbtemplates.All)) {
		t := dbtemplates.All[name]
		out = append(out, apitypes.TemplateInfo{
			Name: t.Name, Description: t.Description, Image: t.Image, MemoryMB: t.MemoryMB,
			MountPath: t.MountPath, Exports: t.Exports,
		})
	}
	return out
}

func newPassword() string { return rand.Text() + rand.Text()[:6] }

type templateOptions struct {
	noDeploy bool

	done func(ok bool)

	keep map[string]string

	// from is the service a restore copies: its image, start command,
	// memory limit, own variables and sensitive marks.
	from *store.Service

	// built, when from runs an image Dock built, deploys that image.
	built *copyStep

	// templateCmd keeps the template's start command: a Redis backup is
	// restored to the files that command reads.
	templateCmd bool
}

// builtImage is the image of ss's active release for its copy name to
// run, nil when ss runs an image by name or has no active release.
func (c *Core) builtImage(ctx context.Context, ss svcScope, name string) (*copyStep, error) {
	if ss.svc.Image != "" {
		return nil, nil
	}
	if _, err := c.store.GetActiveRelease(ctx, ss.svc.ID); store.IsNotFound(err) {
		return nil, nil
	}
	return c.copyImage(ctx, ss, name)
}

func (c *Core) createFromTemplate(ctx context.Context, a Actor, es envScope, name string, t dbtemplates.Template, opts templateOptions) (svcScope, error) {
	var ss svcScope
	image, command, memory := "", t.Cmd, int64(t.MemoryMB)
	vars := map[string]string{}
	if src := opts.from; src != nil {
		image, memory = src.Image, src.MemoryMb
		if !opts.templateCmd && (image != "" || opts.built != nil) {
			command = src.StartCommand
		}
		var err error
		if vars, err = c.ownValues(ctx, svcScope{es, *src}); err != nil {
			return ss, err
		}
	}
	runs := image
	if opts.built != nil {
		runs, opts.built.ownCommand = opts.built.imageRef, opts.templateCmd
	} else if image == "" {
		image = c.templateImage(ctx, c.store.Queries, t)
		runs = image
	}
	maps.Copy(vars, t.Vars(name, newPassword()))
	maps.Copy(vars, opts.keep)
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		s, err := q.CreateService(ctx, store.CreateServiceParams{
			EnvironmentID: es.env.ID, Name: name, Image: image, StartCommand: command, MemoryMb: memory,
			SecurityHeaders: true, // as every new service (ADR 0107)
		})
		if store.IsUnique(err) {

			if held, gerr := q.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: es.env.ID, Name: name}); gerr == nil && held.ArchivedAt != nil {
				if opts.from != nil {
					return conflict("service %q in %s is archived and still holds that name; restore under another name with `--as <name>`", name, es)
				}
				return conflict("service %q in %s is archived and still holds that name; pick another name", name, es)
			}
			return conflict("service %q already exists in %s", name, es)
		}
		if err != nil {
			return err
		}
		if err := q.SetServiceTemplate(ctx, store.SetServiceTemplateParams{Template: string(t.Name), ID: s.ID}); err != nil {
			return err
		}
		s.Template = string(t.Name)
		if t.Database != "" {
			if s, err = q.SetServiceDatabaseSettings(ctx, store.SetServiceDatabaseSettingsParams{Database: string(t.Database), ID: s.ID}); err != nil {
				return err
			}
		}
		ss = svcScope{es, s}
		if _, err := q.CreateVolume(ctx, store.CreateVolumeParams{
			ServiceID: s.ID, Name: dbtemplates.Volume, MountPath: t.MountPath, Pending: true, DockerName: ss.public().DockerName(dbtemplates.Volume),
		}); err != nil {
			return err
		}
		if opts.from != nil {
			copied := store.CopySensitiveMarksParams{ToService: s.ID, FromService: opts.from.ID}
			if err := q.CopySensitiveMarks(ctx, copied); err != nil {
				return err
			}
			if err := q.CopySensitiveKeys(ctx, store.CopySensitiveKeysParams(copied)); err != nil {
				return err
			}
		}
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
		fmt.Sprintf("created service from the %s template (%s), with a volume and generated credentials", t.Name, runs))
	if opts.noDeploy {
		return ss, nil
	}
	return ss, c.deployTemplate(ctx, a, ss, nil, opts.done)
}

func (c *Core) deployTemplate(ctx context.Context, a Actor, ss svcScope, built *copyStep, done func(ok bool)) error {
	spec := releaseSpec{source: apitypes.SourceImage, done: done}
	if built != nil {
		spec = releaseSpec{source: apitypes.SourcePromote, copied: built, applyStaged: true, done: done}
	}
	rel, err := c.startRelease(ctx, a, ss, spec)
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
	t, ok := dbtemplates.Of(ss.svc)
	if !ok || t.Database == "" {
		return
	}
	_, err := c.store.GetDataAccess(ctx, ss.svc.ID)
	needSetup := store.IsNotFound(err)
	if err != nil && !needSetup {
		return
	}
	wantStats := t.Database == apitypes.DatabasePostgres && loadsQueryStats(ss.svc.StartCommand)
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

var sharedTemplates = []apitypes.Template{apitypes.TemplatePostgres, apitypes.TemplatePgvector}

// CreateSharedDatabase makes a database that several projects can use, or
// adds one for another environment to a shared database that exists: a
// service named as it in a project of its own. It deploys at once.
func (c *Core) CreateSharedDatabase(ctx context.Context, a Actor, req apitypes.CreateDatabaseRequest) (apitypes.Service, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "creating a shared database"); err != nil {
		return apitypes.Service{}, err
	}
	if err := validProjectName(req.Name); err != nil {
		return apitypes.Service{}, err
	}
	if req.Name == sharedScope || req.Name == orgScope {
		return apitypes.Service{}, invalid("%q is reserved for variable references (${{%s.KEY}})", req.Name, req.Name)
	}
	if req.Template == "" {
		req.Template = apitypes.TemplatePostgres
	}
	if !slices.Contains(sharedTemplates, req.Template) {
		return apitypes.Service{}, invalid("a shared database is Postgres or pgvector, not %q", req.Template)
	}
	if req.Environment == "" {
		req.Environment = "production"
	}
	if err := validName("environment", req.Environment); err != nil {
		return apitypes.Service{}, err
	}
	kind, err := c.kindFor(ctx, a.OrgID, req.Environment, req.Kind)
	if err != nil {
		return apitypes.Service{}, err
	}
	if err := c.mayChooseServer(a, req.Server); err != nil {
		return apitypes.Service{}, err
	}
	var es envScope
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		p, err := q.GetProjectByName(ctx, store.GetProjectByNameParams{OrgID: a.OrgID, Name: req.Name})
		switch {
		case store.IsNotFound(err):
			p, err = q.CreateDatabaseProject(ctx, store.CreateDatabaseProjectParams{OrgID: a.OrgID, Name: req.Name})
		case err == nil && p.Kind != string(apitypes.ProjectDatabase):
			return conflict("a project is named %s; pick another name for the database", req.Name)
		case err == nil:
			err = notArchived(p)
		}
		if err != nil {
			return err
		}
		e, err := q.GetEnvironmentByName(ctx, store.GetEnvironmentByNameParams{ProjectID: p.ID, Name: req.Environment})
		switch {
		case store.IsNotFound(err):
			e, err = c.createEnv(ctx, q, p, newEnv{name: req.Environment, kind: kind, server: req.Server})
		case err == nil:
			// One without its service is left from a create that was cut short.
			_, held := q.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: e.ID, Name: p.Name})
			if !store.IsNotFound(held) {
				return cmp.Or(held, conflict("the shared database %s already has one for %s", req.Name, req.Environment))
			}
		}
		es = envScope{p, e}
		return err
	})
	if err != nil {
		return apitypes.Service{}, err
	}
	c.audit(ctx, a, "database.create", &es.project, &es.env, es.String(), fmt.Sprintf("created a shared database for %s", es.env.Name))
	ss, err := c.createFromTemplate(ctx, a, es, req.Name, sharedTemplate(req.Template), templateOptions{})
	if ss.svc.ID == 0 {
		return apitypes.Service{}, err
	}
	svc, terr := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	if err != nil {
		return svc, err
	}
	return svc, terr
}

// sharedTemplate is a database template with room for several projects'
// connections.
func sharedTemplate(name apitypes.Template) dbtemplates.Template {
	t := dbtemplates.All[name]
	t.Cmd = strings.Replace(t.Cmd, "max_connections=50", "max_connections=100", 1)
	return t
}
