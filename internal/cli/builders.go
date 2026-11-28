package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// newBuilderCmd is `dock builder`: the servers that build images, set
// from Dock rather than their config files (ADR 0113).
func newBuilderCmd(g *globals) *cobra.Command {
	cmd := group(&cobra.Command{
		Use:   "builder",
		Short: "Servers that build images: their caps, parallel builds and what they build (admin)",
	})
	cmd.AddCommand(newBuilderListCmd(g), newBuilderAddCmd(g), newBuilderUpdateCmd(g), newBuilderRemoveCmd(g))
	return cmd
}

func newBuilderListCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List builders with BuildKit's state, caps and what they build",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			bs, err := get[apitypes.Builders](cmd.Context(), s, apiPrefix+"/builders")
			if err != nil {
				return err
			}
			return g.io.Print(bs, func() error {
				if !bs.Registry {
					g.io.Warnf("Builds run where the app runs, because there's no registry.")
				}
				t := g.io.Table("builder", "buildkit", "builds", "only for", "parallel", "memory", "cpus", "timeout", "scans")
				for _, b := range bs.Builders {
					name := b.Server
					if b.Local {
						name += " (control plane, builds last)"
					}
					t.Row(name, string(b.BuildKit), builderKinds(b), dash(builderOnly(b.Only)), strconv.Itoa(b.Parallel),
						memoryPerBuild(b), cpuWords(b), fmt.Sprintf("%d min", b.TimeoutMinutes), dash(kindList(b.ScansProduction, b.ScansNonProduction)))
				}
				return t.Flush()
			})
		},
	}
}

// builderKinds names the kinds b builds: "everything" for all three.
func builderKinds(b apitypes.Builder) string {
	var kinds []string
	for _, k := range []struct {
		on   bool
		word string
	}{{b.BuildsProduction, "production"}, {b.BuildsNonProduction, "non-production"}, {b.BuildsPreviews, "previews"}} {
		if k.on {
			kinds = append(kinds, k.word)
		}
	}
	if len(kinds) == 3 {
		return "everything"
	}
	return strings.Join(kinds, ", ")
}

// builderOnly is a builder's limit: "org, org/project"; "" for every org.
func builderOnly(only []apitypes.BuilderScope) string {
	names := make([]string, 0, len(only))
	for _, o := range only {
		names = append(names, strings.TrimSuffix(o.Org+"/"+o.Project, "/"))
	}
	return strings.Join(names, ", ")
}

// memoryPerBuild is a builder's memory and, building in parallel, each
// build's share of it.
func memoryPerBuild(b apitypes.Builder) string {
	out := fmt.Sprintf("%d MB", b.MemoryMB)
	if b.Parallel > 1 {
		out += fmt.Sprintf(" (%d MB a build)", b.MemoryMB/b.Parallel)
	}
	if b.Pending {
		out += ", newer when idle"
	}
	return out
}

// cpuWords is a builder's CPU cap: "4 (default)" when it is the default.
func cpuWords(b apitypes.Builder) string {
	switch {
	case b.CPUs > 0:
		return strconv.FormatFloat(b.CPUs, 'g', -1, 64)
	case b.EffectiveCPUs > 0:
		return strconv.FormatFloat(b.EffectiveCPUs, 'g', -1, 64) + " (default)"
	}
	return "half its cores"
}

// builderFlags are the settings `dock builder add` and `update` take.
type builderFlags struct {
	memory, timeout, parallel int
	cpus                      float64
	builds, only, scans       string
}

func (f *builderFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.IntVar(&f.memory, "memory", 0, "BuildKit's memory cap in MB, shared by the builds at once")
	fl.Float64Var(&f.cpus, "cpus", 0, "BuildKit's CPU cap (0: half the server's cores, at least two)")
	fl.IntVar(&f.parallel, "parallel", 0, "builds at once, 1 to 16")
	fl.IntVar(&f.timeout, "timeout", 0, "minutes a build may run")
	fl.StringVar(&f.builds, "builds", "", "kinds it builds: all, or a list of production, non-production and previews")
	fl.StringVar(&f.only, "only", "", `orgs or org/projects it builds for, comma-separated ("" for every org)`)
	fl.StringVar(&f.scans, "scans", "", "kinds whose images it scans: all, production, non-production or none")
}

// request turns the flags given into an update.
func (f *builderFlags) request(cmd *cobra.Command) (apitypes.UpdateBuilderRequest, error) {
	var req apitypes.UpdateBuilderRequest
	changed := cmd.Flags().Changed
	if changed("memory") {
		req.MemoryMB = &f.memory
	}
	if changed("cpus") {
		req.CPUs = &f.cpus
	}
	if changed("parallel") {
		if f.parallel < 1 || f.parallel > 16 {
			return req, usageError("--parallel goes from 1 to 16", "Pass --parallel 2, for example.")
		}
		req.Parallel = &f.parallel
	}
	if changed("timeout") {
		req.TimeoutMinutes = &f.timeout
	}
	if changed("builds") {
		p, np, pv := false, false, false
		for _, k := range strings.Split(f.builds, ",") {
			switch strings.TrimSpace(k) {
			case "all":
				p, np, pv = true, true, true
			case "production":
				p = true
			case "non-production":
				np = true
			case "previews", "preview":
				pv = true
			default:
				return req, usageError("unknown --builds "+k, "Pass --builds all, or a list of production, non-production and previews.")
			}
		}
		req.BuildsProduction, req.BuildsNonProduction, req.BuildsPreviews = &p, &np, &pv
	}
	if changed("only") {
		only := []apitypes.BuilderScope{}
		for item := range strings.SplitSeq(f.only, ",") {
			if item = strings.TrimSpace(item); item == "" {
				continue
			}
			org, project, _ := strings.Cut(item, "/")
			only = append(only, apitypes.BuilderScope{Org: org, Project: project})
		}
		req.Only = &only
	}
	if changed("scans") {
		p, np := f.scans == "all" || f.scans == "production", f.scans == "all" || f.scans == "non-production"
		if !p && !np && f.scans != "none" {
			return req, usageError("unknown --scans "+f.scans, "Pass --scans all, production, non-production or none.")
		}
		req.ScansProduction, req.ScansNonProduction = &p, &np
	}
	return req, nil
}

const builderLong = `A builder's memory cap is shared by the builds it runs at once (--parallel):
each gets about memory / parallel, and under about 1 GB a build, builds start
failing on memory. New caps take effect when no build runs there. Production
builds get production's variables and secrets, so only let servers you trust
with them build production. The control plane builds only while no other
builder for a build is online. Without the registry, builds run where the app
runs.`

func newBuilderAddCmd(g *globals) *cobra.Command {
	var f builderFlags
	cmd := &cobra.Command{
		Use:   "add <server>",
		Short: "Make a server a builder (admin)",
		Long: "Make a server a builder: Dock turns building on there. Unset, it builds\n" +
			"everything for every org, one build at a time, with a quarter of the server's\n" +
			"memory (2 to 8 GB).\n\n" + builderLong,
		Example: `  dock builder add homelab
  dock builder add homelab --parallel 3 --memory 6144
  dock builder add edge-2 --builds production --only enhet14`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			u, err := f.request(cmd)
			if err != nil {
				return err
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			b, err := send[apitypes.Builder](cmd.Context(), s, http.MethodPost, apiPrefix+"/builders", apitypes.AddBuilderRequest{Server: args[0], UpdateBuilderRequest: u})
			if err != nil {
				return err
			}
			return g.io.Print(b, func() error {
				g.io.Successf("%s builds %s, %d at once, with %s", b.Server, builderKinds(b), b.Parallel, memoryPerBuild(b))
				return nil
			})
		},
	}
	f.register(cmd)
	return cmd
}

func newBuilderUpdateCmd(g *globals) *cobra.Command {
	var f builderFlags
	cmd := &cobra.Command{
		Use:   "update <server>",
		Short: "Change a builder's caps, parallel builds, timeout and what it builds (admin)",
		Long:  "Change a builder's settings; only the flags given change.\n\n" + builderLong,
		Example: `  dock builder update homelab --parallel 3 --memory 6144
  dock builder update edge-2 --builds production --only enhet14,nordtempo/homepage
  dock builder update edge-2 --only ""
  dock builder update homelab --scans all`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := f.request(cmd)
			if err != nil {
				return err
			}
			if req == (apitypes.UpdateBuilderRequest{}) {
				return usageError("nothing to change", "Pass --memory, --cpus, --parallel, --timeout, --builds, --only or --scans.")
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			b, err := send[apitypes.Builder](cmd.Context(), s, http.MethodPatch, apiPrefix+"/builders/"+url.PathEscape(args[0]), req)
			if err != nil {
				return err
			}
			return g.io.Print(b, func() error {
				g.io.Successf("%s builds %s, %d at once, with %s", b.Server, builderKinds(b), b.Parallel, memoryPerBuild(b))
				if b.MemoryMB/b.Parallel < 1024 {
					g.io.Warnf("%d MB a build: under about 1 GB, builds often fail on memory.", b.MemoryMB/b.Parallel)
				}
				return nil
			})
		},
	}
	f.register(cmd)
	return cmd
}

func newBuilderRemoveCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "remove <server>",
		Aliases: []string{"rm"},
		Short:   "Stop a server building (admin)",
		Long:    "Stop a server building: builds running there finish, new ones go to other\nbuilders. Its settings stay for if it builds again.",
		Example: `  dock builder remove edge-2`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, apiPrefix+"/builders/"+url.PathEscape(args[0])); err != nil {
				return err
			}
			return g.io.Print(struct{}{}, func() error {
				g.io.Successf("%s no longer builds", args[0])
				return nil
			})
		},
	}
}
