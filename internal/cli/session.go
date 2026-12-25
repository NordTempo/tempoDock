package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/clientconfig"
)

const apiPrefix = "/api/" + apitypes.APIVersion

type session struct {
	api    *apiclient.Client
	cfg    userConfig
	server clientconfig.Resolved
	link   *clientconfig.Link

	said map[releaseKey]string
}

func (g *globals) connect() (*session, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	_, link := cfg.currentLink()
	r, err := cfg.resolveFor(link)
	if err != nil {
		return nil, err
	}
	if err := checkTokens(r); err != nil {
		return nil, err
	}
	if r.Token == "" && r.PlatformToken != "" {

		r.Token = r.PlatformToken
	}
	if r.Token == "" {
		return nil, &output.Error{
			Exit:    output.ExitAuth,
			Message: "no API token for " + r.Server,
			Hint:    fmt.Sprintf("Run `dock login %s`, or set %s and %s.", r.Server, clientconfig.EnvURL, clientconfig.EnvToken),
		}
	}
	if g.org != "" {
		r.Org = g.org
	}
	api, err := apiclient.New(r.Server, r.Token)
	if err != nil {
		return nil, err
	}
	api.Org, api.Reason = r.Org, g.reason
	api.SetPlatformToken(r.PlatformToken)
	g.warnPlaintext(api, r.Server)
	if api.Remote() && !g.io.JSON {
		to := r.Server + " (" + clientconfig.EnvURL + ")"
		if r.Name != "" {
			to = r.Name + " (" + r.Server + ")"
		}
		api.BeforeChange = func() { _, _ = fmt.Fprintln(g.io.Err, "→", to) }
	}
	return &session{api: api, cfg: cfg, server: r, link: link}, nil
}

func (g *globals) warnPlaintext(api *apiclient.Client, server string) {
	if g.warnedPlain || !api.Remote() || !api.Plaintext() {
		return
	}
	g.warnedPlain = true
	_, _ = fmt.Fprintf(g.io.Err, "%s %s is plain http: your token and any keys, passwords and variables go to it unencrypted. Serve Dock over HTTPS with `dock address set <hostname>`, or ignore this over an encrypted tunnel such as Tailscale.\n", output.GlyphWarn, server)
}

func checkTokens(r clientconfig.Resolved) error {
	from := "the token of context " + r.Name + " (dock login stores it in the config file)"
	platformFrom := "the platform login of context " + r.Name
	if r.Source == clientconfig.SourceEnvURL {
		from, platformFrom = clientconfig.EnvToken, clientconfig.EnvPlatformToken
	}
	for _, t := range []struct{ token, from string }{{r.Token, from}, {r.PlatformToken, platformFrom}} {
		if strings.IndexFunc(t.token, func(c rune) bool { return c <= ' ' || c == 0x7f }) >= 0 {
			return &output.Error{
				Exit:    output.ExitUsage,
				Message: "malformed token in " + t.from + ": it has a space, newline or control character",
				Hint:    "Set it again without them, like `printf %s \"$TOKEN\" | dock login <url> --token-stdin`, or fix the environment variable.",
			}
		}
	}
	return nil
}

func get[T any](ctx context.Context, s *session, path string) (T, error) {
	return apiclient.Get[T](ctx, s.api, path)
}

func send[T any](ctx context.Context, s *session, method, path string, in any) (T, error) {
	var out T
	err := s.api.JSON(ctx, method, path, in, &out)
	return out, err
}

func del(ctx context.Context, s *session, path string) error {
	return s.api.JSON(ctx, http.MethodDelete, path, nil, nil)
}

type target struct {
	Project, Environment, Service string
}

func (t target) projectPath() string { return apiPrefix + "/projects/" + url.PathEscape(t.Project) }

func (t target) envPath() string {
	return t.projectPath() + "/environments/" + url.PathEscape(t.Environment)
}

func (t target) servicePath() string {
	return t.envPath() + "/services/" + url.PathEscape(t.Service)
}

// String is "project/environment[/service]".
func (t target) String() string {
	parts := []string{t.Project, t.Environment}
	if t.Service != "" {
		parts = append(parts, t.Service)
	}
	return strings.Join(parts, "/")
}

func (t target) flags() string {
	parts := make([]string, 0, 6)
	for _, f := range [...]struct{ flag, name string }{{"-p", t.Project}, {"-e", t.Environment}, {"-s", t.Service}} {
		if f.name != "" {
			parts = append(parts, f.flag, f.name)
		}
	}
	return strings.Join(parts, " ")
}

func releaseTarget(r apitypes.Release) target {
	return target{r.Project, r.Environment, r.Service}
}

type scope int

const (
	needProject scope = iota
	needEnvironment
	needService
)

type targetFlags struct {
	project, environment, service string
}

func (f *targetFlags) add(cmd *cobra.Command, s scope) {
	cmd.Flags().StringVarP(&f.project, "project", "p", "", "project (default: the linked one)")
	if s >= needEnvironment {
		cmd.Flags().StringVarP(&f.environment, "environment", "e", "", "environment (default: the linked one)")
	}
	if s >= needService {
		cmd.Flags().StringVarP(&f.service, "service", "s", "", "service (default: the linked one)")
	}
}

func (f targetFlags) resolve(link *clientconfig.Link, s scope) (target, error) {
	var t target
	if link != nil {
		t = target{link.Project.Name, link.Environment.Name, link.Service.Name}
	}
	if f.project != "" && f.project != t.Project {
		t = target{Project: f.project}
	}
	if f.environment != "" {
		t.Environment = f.environment
	}
	if f.service != "" {
		t.Service = f.service
	}
	switch {
	case t.Project == "":
		return t, noTarget("project", "Pass --project, or link this directory with `dock link`. No project yet? `dock project create <name>`.")
	case s >= needEnvironment && t.Environment == "":
		return t, noTarget("environment", "Pass --environment, or link this directory with `dock link`.")
	case s >= needService && t.Service == "":
		return t, noTarget("service", "Pass --service, or link this directory to a service with `dock link --service <name>`.")
	}
	return t, nil
}

func noTarget(what, hint string) error {
	return &output.Error{Exit: output.ExitUsage, Message: "no " + what + " selected; missing --" + what, Hint: hint}
}

func (g *globals) open(f targetFlags, s scope) (*session, target, error) {
	sess, err := g.connect()
	if err != nil {
		return nil, target{}, err
	}
	if f.project == "" {
		if err := sess.refreshLinkedProject(g.ctx); err != nil {
			return nil, target{}, err
		}
		if sess.link != nil {
			sess.api.ProjectID = sess.link.Project.ID
		}
		if f.service == "" && (f.environment == "" || sess.link != nil && f.environment == sess.link.Environment.Name) {
			if err := sess.refreshLinkedService(g.ctx, s); err != nil {
				return nil, target{}, err
			}
		}
	}
	t, err := f.resolve(sess.link, s)

	if err != nil && s >= needEnvironment && t.Project != "" && t.Environment == "" {
		if env := sess.onlyEnvironment(g.ctx, t); env != "" {
			f.environment = env
			t, err = f.resolve(sess.link, s)
		}
	}
	return sess, t, err
}

func (s *session) onlyEnvironment(ctx context.Context, t target) string {
	envs, err := get[[]apitypes.Environment](ctx, s, t.projectPath()+"/environments")
	if err != nil || len(envs) != 1 {
		return ""
	}
	return envs[0].Name
}

func (s *session) refreshLinkedProject(ctx context.Context) error {
	if s.link == nil {
		return nil
	}
	if s.link.Project.ID == "" {
		return noTarget("project identity in this directory's old link", "Link this directory again with `dock link -p <project>`.")
	}
	p, err := get[apitypes.Project](ctx, s, apiPrefix+"/project-ids/"+url.PathEscape(s.link.Project.ID))
	if err != nil {
		if e, ok := errors.AsType[*output.Error](err); ok {
			dup := *e
			dup.Hint = "Check the project and organization, then link this directory again with `dock link -p <project>`."
			return &dup
		}
		return err
	}
	link := *s.link
	link.Project.Name = p.Name
	s.link = &link
	return nil
}

// refreshLinkedService gives the linked service the name it has now. One that
// is gone is an error where a command needs a service, and else none.
func (s *session) refreshLinkedService(ctx context.Context, needs scope) error {
	if s.link == nil || s.link.Service.ID == "" {
		return nil
	}
	link := *s.link
	t := target{link.Project.Name, link.Environment.Name, link.Service.Name}
	svcs, err := get[[]apitypes.Service](ctx, s, t.envPath()+"/services")
	if err != nil && (needs >= needService || output.ExitCodeOf(err) != output.ExitNotFound) {
		return err
	}
	i := slices.IndexFunc(svcs, func(svc apitypes.Service) bool { return itoa(svc.ID) == link.Service.ID })
	switch {
	case i >= 0:
		link.Service.Name = svcs[i].Name
	case needs >= needService:
		return &output.Error{
			Exit:    output.ExitNotFound,
			Message: fmt.Sprintf("the linked service %s is no longer in %s/%s", t.Service, t.Project, t.Environment),
			Hint:    "Pass --service, or link this directory again with `dock link --service <name>`.",
		}
	default:
		link.Service = clientconfig.Ref{}
	}
	s.link = &link
	return nil
}
