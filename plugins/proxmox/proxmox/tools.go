package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolGuest = "guest_status"
	toolNode  = "node_status"
	toolTasks = "recent_tasks"

	kindGuest   pluginsdk.TargetKind = "proxmox/guest"
	kindNode    pluginsdk.TargetKind = "proxmox/node"
	kindCluster pluginsdk.TargetKind = "proxmox/cluster"

	maxHours     = 720
	defaultHours = 24
)

// Tools is the plugin's tool manifest. Every tool here only reads.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	read := func(name, title, description string, target pluginsdk.TargetKind, param pluginsdk.ToolParam) pluginsdk.ToolSpec {
		return pluginsdk.ToolSpec{
			Name: name, Version: 1, Title: title, Description: description,
			Targets: []pluginsdk.TargetKind{target}, Params: []pluginsdk.ToolParam{param},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		}
	}
	return []pluginsdk.ToolSpec{
		read(toolGuest, "Read a guest's status",
			"Returns whether a virtual machine or container runs and on which node, its processor and memory use, its snapshots, whether a backup job covers it, how the last backup runs on its node ended, and whether its guest agent answers. The backups themselves can't be seen with a token that only reads. Notes and cloud-init settings are never returned.", kindGuest,
			pluginsdk.ToolParam{Name: "name", Description: "Number or name of the virtual machine or container. Use the number when two have the same name", Type: pluginsdk.ParamString, Required: true, MaxLength: 255}),
		read(toolNode, "Read the nodes' status",
			"Returns whether each node is up, its load, memory and root disk, how full its storages are, the health of its disks and ZFS pools, and how many updates wait, with a list of what looks wrong. Use it first when something in Proxmox seems broken.", kindNode,
			pluginsdk.ToolParam{Name: "name", Description: "Name of one node. Leave it out for all of them", Type: pluginsdk.ParamString, MaxLength: 255}),
		read(toolTasks, "Read the tasks that went wrong",
			"Returns the backups, starts, migrations and other tasks that failed or ended with warnings, newest first, with the kind of problem where Proxmox names a known one. The text of a task's log is never returned.", kindCluster,
			pluginsdk.ToolParam{Name: "hours", Description: "How many hours to look back. Leave it out for the last 24", Type: pluginsdk.ParamInt, Min: 1, Max: maxHours}),
	}
}

// PlanTool refuses, because a read has no plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads, so there is nothing to plan", req.Tool)
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, true); err != nil {
		return nil, err
	}
	set, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c := newClient(set)
	c.timeout = toolTimeout
	defer c.close()
	result, err := c.read(ctx, req)
	return result, wireError(err)
}

func (c *client) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	resources, err := c.resources(ctx)
	if err != nil {
		return nil, err
	}
	members, err := c.members(ctx)
	if err != nil {
		return nil, err
	}
	home := &cluster{resources: resources, online: map[string]bool{}}
	for _, m := range members {
		switch m.Type {
		case "cluster":
			home.name = m.Name
		case "node":
			home.nodes = append(home.nodes, m.Name)
			home.online[m.Name] = bool(m.Online)
		}
	}
	slices.Sort(home.nodes)
	if home.name == "" && len(home.nodes) > 0 {
		home.name = home.nodes[0]
	}

	result := &pluginsdk.ToolResult{}
	var out any
	switch req.Tool {
	case toolGuest:
		var g *resource
		if g, err = home.guest(req.StringParam("name")); err != nil {
			return nil, err
		}
		result.Target, result.TargetKind = "guest/"+g.id(), kindGuest
		out, result.Summary = c.guestStatus(ctx, home, g)
	case toolNode:
		nodes := home.nodes
		result.Target, result.TargetKind = "cluster/"+home.name, kindNode
		if name := strings.TrimSpace(req.StringParam("name")); name != "" {
			i := slices.IndexFunc(home.nodes, func(n string) bool { return strings.EqualFold(n, name) })
			if i < 0 {
				return nil, status.Errorf(codes.NotFound, "there is no node %q. The nodes are %s", name, strings.Join(home.nodes, ", "))
			}
			nodes = home.nodes[i : i+1]
			result.Target = "node/" + nodes[0]
		}
		out, result.Summary = c.nodesStatus(ctx, home, nodes)
		if rights, err := c.permissions(ctx); err == nil {
			if warning := tooStrong(rights, c.s.tokenName); warning != "" {
				result.Warnings = []string{warning}
			}
		}
	case toolTasks:
		hours, ok := req.IntParam("hours")
		if !ok {
			hours = defaultHours
		}
		result.Target, result.TargetKind = "cluster/"+home.name, kindCluster
		out, result.Summary = c.recentTasks(ctx, home, int(hours))
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	// A part that wasn't read is named in the answer, unless the whole call was stopped.
	if err = errors.Join(err, ctx.Err()); err != nil {
		return nil, err
	}
	if result.Output, err = json.Marshal(out); err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// Whoever makes a guest picks its name and tags, and what is inside picks its host name, so no answer is trusted.
	result.Untrusted = true
	return result, nil
}

// cluster is what a tool needs to know before it reads one thing.
type cluster struct {
	name      string
	nodes     []string
	online    map[string]bool
	resources []resource
}

// guest finds a guest by its number, else by its name. Two guests may share a name, and then the answer asks for the number.
func (h *cluster) guest(asked string) (*resource, error) {
	asked = strings.TrimSpace(asked)
	var found []*resource
	for i := range h.resources {
		r := &h.resources[i]
		if !r.isGuest() {
			continue
		}
		if r.id() == asked {
			return r, nil
		}
		if strings.EqualFold(r.Name, asked) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return nil, status.Errorf(codes.NotFound, "Proxmox has no virtual machine or container %q, or doesn't know its name while its node is down. Try its number", asked)
	case 1:
		return found[0], nil
	}
	var which []string
	for _, g := range found {
		which = append(which, fmt.Sprintf("%s on %s", g.id(), g.Node))
	}
	return nil, status.Errorf(codes.InvalidArgument, "%d guests are called %q: %s. Ask with the number", len(found), asked, strings.Join(which, ", "))
}

// wireError gives an error the gRPC code that says what to do about it, since errors otherwise all arrive as Unknown.
func wireError(err error) error {
	var e *apiError
	if !errors.As(err, &e) {
		return err
	}
	switch {
	case e.status == http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case e.status == http.StatusUnauthorized:
		return status.Error(codes.Unauthenticated, err.Error())
	case e.status >= 595:
		return status.Error(codes.Unavailable, err.Error())
	}
	return err
}
