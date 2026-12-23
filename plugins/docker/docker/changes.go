package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	toolRestart = "restart_container"
	toolStop    = "stop_container"
	toolStart   = "start_container"

	labelTools = "marmot.tools"

	// changeTimeout is how long Docker may take over one change. Marmot gives a change two minutes in all, and the check afterwards needs its share.
	changeTimeout = 75 * time.Second
	// settleChecks is how often a started container is looked at before the answer is given, and steadyChecks how often in a row one without a health check has to run.
	settleChecks = 30
	steadyChecks = 5
)

// checkEvery is the pause between two looks at a started container.
var checkEvery = time.Second

// ToolsConfig bounds what tools may change, on top of what the filter in front of Docker lets through.
type ToolsConfig struct {
	Containers []string `json:"containers,omitempty" label:"Containers tools may change" description:"Names of containers or compose projects that tools may restart, stop and start. Use * for all of them. Empty allows none. Marmot's own containers and those labelled marmot.tools=false are never changed."`
}

func (t ToolsConfig) allows(c *containerInfo) bool {
	return slices.ContainsFunc(t.Containers, func(e string) bool {
		return e == "*" || e == c.Name || (e != "" && e == c.Config.Labels[labelProject])
	})
}

// verbs are the only changes there are: the last part of the call, and the states a container has to be in.
var verbs = map[string]struct {
	call, title string
	from        []string
}{
	toolRestart: {"restart", "Restart", []string{"running", "restarting", "paused"}},
	toolStop:    {"stop", "Stop", []string{"running", "restarting", "paused"}},
	toolStart:   {"start", "Start", []string{"exited", "created"}},
}

var (
	errStale   = errors.New("the container has changed since this was planned: plan it again")
	errRefused = errors.New("refused")
	errDenied  = errors.New("not allowed")
)

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func denied(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errDenied, fmt.Sprintf(format, args...))
}

// change is one planned change with what it needs to run.
type change struct {
	plan   pluginsdk.ToolPlan
	target *containerInfo
	call   string
}

// planChange looks at the container and everything that needs it. It only reads.
func (c *client) planChange(ctx context.Context, config *Config, ep *endpoint, req pluginsdk.ToolRequest) (*change, error) {
	verb, ok := verbs[req.Tool]
	if !ok {
		return nil, refused("%s only reads, so there is nothing to plan", req.Tool)
	}
	target, err := c.named(ctx, req.StringParam("container"))
	if err != nil {
		return nil, err
	}
	// A guard against the easy mistake and no boundary: whoever holds the socket can do far more than the three calls here.
	if socket := path.Clean(ep.socket); socket == "/var/run/docker.sock" || socket == "/run/docker.sock" {
		return nil, denied("changes do not go to the machine's Docker socket itself. Run marmot docker-proxy --level lifecycle in front of it")
	}
	if strings.EqualFold(target.Config.Labels[labelTools], "false") {
		return nil, denied("%s is labelled %s=false", target.Name, labelTools)
	}
	if !config.Tools.allows(target) {
		return nil, denied("tools.containers does not let tools change %s. Whoever may edit the pipeline can add it there", target.Name)
	}
	all, err := c.everyContainer(ctx)
	if err != nil {
		return nil, err
	}
	if why := (&marmot{self: ownContainer(), remote: c.remote.Load()}).reliesOn(target, all); why != "" {
		return nil, denied("%s is never changed by Marmot, because %s. Do it on the Docker host", target.Name, why)
	}
	if !slices.Contains(verb.from, target.State.Status) {
		return nil, refused("%s is %s, so there is nothing to %s", target.Name, target.State.Status, verb.call)
	}
	if req.Tool == toolStop && target.HostConfig.AutoRemove {
		return nil, refused("%s was started with --rm, so stopping it would delete it and it could not be started again", target.Name)
	}

	warnings, dependants := consequences(req.Tool, target, all)
	after := "running"
	if req.Tool == toolStop {
		after = "exited"
	}
	return &change{target: target, call: verb.call, plan: pluginsdk.ToolPlan{
		Target: "container/" + target.Name, TargetKind: kindContainer,
		Summary: verb.title + " " + target.Name,
		Before:  state(target.State.Status), After: state(after),
		Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", target.State.Status, after),
		Precondition: fingerprint(req.Tool, target, dependants), Warnings: warnings,
	}}, nil
}

func state(s string) json.RawMessage { return json.RawMessage(fmt.Sprintf(`{"state":%q}`, s)) }

// consequences says who feels the change, in words for the person who approves it.
func consequences(tool string, target *containerInfo, all []*containerInfo) (warnings, dependants []string) {
	for _, o := range all {
		if !holds(needs(o, all), target) {
			continue
		}
		dependants = append(dependants, o.Name)
		switch {
		case tool == toolStart:
		case o.networkOf() == target.ID || o.networkOf() == target.Name:
			warnings = append(warnings, fmt.Sprintf("%s (%s) uses the network of %s and loses it. It needs a restart of its own once %s runs again", o.Name, o.State.Status, target.Name, target.Name))
		default:
			warnings = append(warnings, fmt.Sprintf("%s (%s) depends on %s", o.Name, o.State.Status, target.Name))
		}
	}
	slices.Sort(warnings)
	slices.Sort(dependants)
	if tool == toolStop && target.restartPolicy() == "always" {
		warnings = append(warnings, "Its restart policy is always, so it starts again when Docker or the machine restarts")
	}
	return warnings, dependants
}

// fingerprint binds a change to what its plan saw: this very container, up or down as it was, with the same others needing it. Its start time counts unless it is in a crash loop, where it moves by itself and a stop is wanted all the more.
func fingerprint(tool string, c *containerInfo, dependants []string) string {
	seen := []any{tool, c.ID, c.Image, slices.Contains(verbs[toolStop].from, c.State.Status), dependants}
	if c.RestartCount == 0 {
		seen = append(seen, c.State.StartedAt, c.State.Status)
	}
	data, err := json.Marshal(seen)
	if err != nil {
		panic(fmt.Sprintf("docker: encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// makeChange plans again, refuses if anything differs, sends the one call and says what came of it.
func (c *client) makeChange(ctx context.Context, config *Config, ep *endpoint, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ch, err := c.planChange(ctx, config, ep, req)
	if err != nil {
		return nil, err
	}
	if ch.plan.Precondition != req.Precondition {
		return nil, errStale
	}
	if err := c.post(ctx, ch.target.ID, ch.call); err != nil {
		return nil, err
	}
	name := ch.target.Name
	result := &pluginsdk.ToolResult{Target: ch.plan.Target, TargetKind: kindContainer, Before: ch.plan.Before, After: ch.plan.After}
	undo := map[string]string{toolStop: toolStart, toolStart: toolStop}[req.Tool]
	if undo != "" {
		result.Undo = &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"container": name}}
	}
	// The change is made, so from here on nothing is an error: what could not be seen is said.
	now, note, good := c.settle(ctx, ch.target.ID, req.Tool == toolStop)
	if now != "" {
		result.After = state(now)
	}
	result.Summary = fmt.Sprintf("%s %s", name, note)
	if !good {
		result.Warnings = []string{result.Summary}
	}
	return result, nil
}

// settle watches a container after a change until it is clear how it went, and returns its state, a few words and whether all is well.
func (c *client) settle(ctx context.Context, id string, stopped bool) (now, note string, good bool) {
	steady := 0
	for range settleChecks {
		info, err := c.container(ctx, id)
		if isNotFound(err) {
			return "removed", "is gone: Docker removed it when it stopped", false
		}
		if err != nil {
			return "", "was changed, but how it is now could not be read", false
		}
		st := info.State
		switch {
		case stopped && st.Status == "exited":
			return st.Status, fmt.Sprintf("is stopped, with exit code %d", st.ExitCode), true
		case stopped:
			return st.Status, "is " + st.Status + " and not stopped", false
		case st.Status == "exited" || st.Status == "dead":
			return st.Status, fmt.Sprintf("started and stopped again, with exit code %d", st.ExitCode), st.ExitCode == 0
		case info.RestartCount > 0:
			return st.Status, "started and keeps crashing", false
		case info.health() == "healthy":
			return st.Status, "runs and is healthy", true
		case info.health() == "unhealthy":
			return st.Status, "runs but is unhealthy", false
		case info.health() == noHealthCheck:
			if steady++; steady == steadyChecks {
				return st.Status, "runs. It has no health check, so that is all Docker can tell", true
			}
		}
		now = st.Status
		select {
		case <-ctx.Done():
			return now, "was changed, but there was no time to see how it does", false
		case <-time.After(checkEvery):
		}
	}
	return now, "runs, and its health check has not passed yet", false
}

// post sends one of the three changes, by the container's ID.
func (c *client) post(ctx context.Context, id, call string) error {
	if !slices.Contains([]string{"restart", "stop", "start"}, call) {
		return refused("there is no change called %q", call)
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	body, err := c.send(ctx, http.MethodPost, "/containers/"+id+"/"+call, nil)
	if ctx.Err() != nil {
		return fmt.Errorf("Docker is still working on the %s after %s. Read the container's status before you try again", call, changeTimeout) //nolint:staticcheck // a sentence that starts with a name
	}
	if err != nil {
		return err
	}
	return body.Close()
}
