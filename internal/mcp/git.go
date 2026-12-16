package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/mcpkit"
)

func (h *handler) addGitTools(s *mcpkit.Server[core.Actor]) {
	mcpkit.AddTool(s, "git_source", "Repository source",
		"Where a service deploys from on push: repository, branch, dir, watch paths, the queued push, and pushes skipped because they changed nothing watched.",
		mcpkit.ReadOnly, func(ctx context.Context, c *call, in ServiceInput) (mcpkit.Reply, error) {
			ref, err := serviceOf(c, in)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			src, err := h.core.GitStatus(ctx, c.Actor, ref)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			conn := src.Connection
			if conn == nil {
				return mcpkit.Reply{Summary: ref.String() + " has no repository source: it deploys what is sent to it."}, nil
			}
			summary := fmt.Sprintf("%s deploys pushes to %s of %s", ref, conn.Branch, conn.Repo)
			if len(conn.Watch) > 0 {
				summary += " that change " + strings.Join(conn.Watch, ", ")
			} else if conn.Dir != "" {
				summary += " that change " + conn.Dir + "/"
			}
			if n := len(src.Skipped); n > 0 {
				last := src.Skipped[0]
				summary += fmt.Sprintf("; %d skipped pushes, the newest %s (%s); deploy_commit deploys one anyway", n, last.Commit.SHA[:7], last.Reason)
			}
			return mcpkit.Reply{Summary: summary + ".", Data: src}, nil
		})

	mcpkit.AddTool(s, "set_watch_paths", "Set watch paths",
		"Set the paths a push must change to deploy the service: globs from the repository root like apps/web/** or packages/ui/**, ! in front to exclude like !**/*.md. Empty watches its dir.",
		mcpkit.Mutating, func(ctx context.Context, c *call, in struct {
			ServiceInput
			Paths []string `json:"paths" maxItems:"50"`
		}) (mcpkit.Reply, error) {
			ref, err := serviceOf(c, in.ServiceInput)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			conn, err := h.core.SetGitWatch(ctx, c.Actor, ref, in.Paths)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			watch := strings.Join(conn.Watch, ", ")
			switch {
			case watch != "":
			case conn.Dir != "":
				watch = conn.Dir + "/"
			default:
				watch = "the whole repository"
			}
			return mcpkit.Reply{Summary: fmt.Sprintf("%s now deploys pushes that change %s.", ref, watch), Data: conn}, nil
		})

	mcpkit.AddTool(s, "deploy_commit", "Deploy a commit",
		"Deploy a commit, branch or tag of the service's repository (default its branch's head), even a push skipped for its watch paths. It waits for a running deploy; then wait_for_release.",
		mcpkit.Mutating, func(ctx context.Context, c *call, in struct {
			ServiceInput
			Ref string `json:"ref,omitempty" doc:"Commit SHA, branch or tag."`
		}) (mcpkit.Reply, error) {
			ref, err := serviceOf(c, in.ServiceInput)
			if err != nil {
				return mcpkit.Reply{}, err
			}
			res, err := h.core.GitDeploy(ctx, c.Actor, ref, apitypes.GitDeployRequest{Ref: in.Ref})
			if err != nil {
				return mcpkit.Reply{}, err
			}
			return mcpkit.Reply{Summary: fmt.Sprintf("Queued %s %s for %s.", res.Commit.SHA[:7], res.Commit.Message, ref), Data: res}, nil
		})
}
