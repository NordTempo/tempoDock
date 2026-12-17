package cli

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cli/apiclient"
)

// Every container on a server, Dock's or not (ADR
// 2026-12-16-server-containers).

func newServerContainersCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "containers <name>",
		Short: "List every container on a server, Dock's or not (admin)",
		Long: `List every container Docker has on a server, running or not: services',
Dock's own (BuildKit, the registry, jobs), another Dock install's and every
other, with Docker's status, CPU and memory, the image and published ports.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			l, err := get[apitypes.ServerContainers](cmd.Context(), s, apiPrefix+"/servers/"+url.PathEscape(args[0])+"/containers")
			if err != nil {
				return err
			}
			return g.io.Print(l, func() error {
				t := g.io.Table("name", "dock", "status", "cpu", "memory", "image", "ports")
				for _, c := range l.Containers {
					cpu, mem := "-", "-"
					if u := c.Usage; u != nil {
						cpu, mem = fmt.Sprintf("%.1f%%", u.CPUPercent), bytesize(u.MemoryBytes)
					}
					t.Row(c.Name, containerOwner(c), dash(c.Status), cpu, mem, c.Image, dash(containerPorts(c.Ports)))
				}
				return t.Flush()
			})
		},
	}
}

func containerOwner(c apitypes.ServerContainer) string {
	switch c.Owner {
	case apitypes.OwnerService:
		name := "service"
		if c.Service != "" {
			name = c.Project + "/" + c.Environment + "/" + c.Service
		}
		if c.Role != "" {
			name += " (" + c.Role + ")"
		}
		return name
	case apitypes.OwnerDock:
		return c.Role
	case apitypes.OwnerAnotherInstall:
		return "another install"
	case apitypes.OwnerNone:
	}
	return "not Dock's"
}

func containerPorts(ps []apitypes.ContainerPort) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		host := strconv.Itoa(p.HostPort)
		if p.HostIP != "" {
			host = net.JoinHostPort(p.HostIP, host)
		}
		out[i] = fmt.Sprintf("%s->%d/%s", host, p.ContainerPort, p.Protocol)
	}
	return strings.Join(out, " ")
}

const containerHelp = `Only for containers Dock doesn't manage, on a server whose root shell
is on (` + "`dock server update <server> --shell`" + `), and only with a platform login
(` + "`dock login --platform`" + `) whose user is an operator, never a token. Each is in
the platform's audit log.`

func newServerContainerCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "container",
		Short: "Start, stop, restart, remove or read the logs of a container Dock doesn't manage (operators)",
		Long:  "Act on a container on a server that Dock didn't start, by its name or ID\n(`dock server containers` lists them).\n\n" + containerHelp,
	}
	for _, act := range []struct{ name, verb, short string }{
		{"start", "Started", "Start a stopped container Dock doesn't manage"},
		{"stop", "Stopped", "Stop a container Dock doesn't manage (killed after 10 seconds)"},
		{"restart", "Restarted", "Restart a container Dock doesn't manage"},
	} {
		cmd.AddCommand(&cobra.Command{
			Use: act.name + " <server> <container>", Short: act.short + " (operators)", Long: act.short + ".\n\n" + containerHelp,
			Args: cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				return g.containerAction(c, args, http.MethodPost, "/"+act.name, act.verb)
			},
		})
	}
	var yes bool
	rm := &cobra.Command{
		Use: "rm <server> <container>", Short: "Remove a stopped container Dock doesn't manage (operators)",
		Long: "Remove a stopped container Dock doesn't manage. Its volumes stay.\n\n" + containerHelp,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Remove container %s on %s?", args[1], args[0]), "yes"); err != nil {
					return err
				}
			}
			return g.containerAction(c, args, http.MethodDelete, "", "Removed")
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	var f logsFlags
	logs := &cobra.Command{
		Use: "logs <server> <container>", Short: "Show the logs of a container Dock doesn't manage (operators)",
		Long: "Show the output of a container Dock doesn't manage, as Docker keeps it.\n\n" + containerHelp,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			q := url.Values{"tail": {strconv.Itoa(f.tail)}}
			if f.follow {
				q.Set("follow", "true")
			}
			if f.since != "" {
				q.Set("since", f.since)
			}
			return apiclient.Follow(c.Context(), s.api, containerPath(args)+"/logs?"+q.Encode(), func(l apitypes.LogLine) error {
				if g.io.JSON {
					return jsonLine(g.io.Out, l)
				}
				_, err := fmt.Fprintln(g.io.Out, l.Text)
				return err
			})
		},
	}
	logs.Flags().BoolVarP(&f.follow, "follow", "f", false, "keep streaming new lines")
	logs.Flags().IntVarP(&f.tail, "tail", "n", 100, "lines of backlog; 0 for all")
	logs.Flags().StringVar(&f.since, "since", "", "only lines newer than this: a duration like 10m or an RFC 3339 time")
	cmd.AddCommand(rm, logs)
	return cmd
}

func containerPath(args []string) string {
	return apiPrefix + "/servers/" + url.PathEscape(args[0]) + "/containers/" + url.PathEscape(args[1])
}

func (g *globals) containerAction(c *cobra.Command, args []string, method, suffix, verb string) error {
	s, err := g.connect()
	if err != nil {
		return err
	}
	if err := s.api.JSON(c.Context(), method, containerPath(args)+suffix, nil, nil); err != nil {
		return err
	}
	v := struct {
		Server    string `json:"server"`
		Container string `json:"container"`
		Done      string `json:"done"`
	}{args[0], args[1], strings.ToLower(verb)}
	return g.io.Print(v, func() error {
		g.io.Successf("%s container %s on %s", verb, args[1], args[0])
		return nil
	})
}
