package cli

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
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
