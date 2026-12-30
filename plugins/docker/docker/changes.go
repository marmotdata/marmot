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
		e = strings.TrimSpace(e)
		return e == "*" || e == c.Name || (e != "" && e == c.Config.Labels[labelProject])
	})
}

// verbs are the only changes there are: the last part of the call, and the states a container has to be in.
var verbs = map[string]struct {
	call, title string
	from        []string
}{
	toolRestart: {"restart", "Restart", []string{"running", "restarting", "paused", "exited", "created"}},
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

// planChange looks at the container and everything that needs it. It changes nothing.
func (c *client) planChange(ctx context.Context, config *Config, ep *endpoint, req pluginsdk.ToolRequest) (*change, error) {
	verb, ok := verbs[req.Tool]
	if !ok {
		return nil, refused("%s only reads, so there is nothing to plan", req.Tool)
	}
	target, err := c.named(ctx, req.StringParam("name"))
	if err != nil {
		return nil, err
	}
	// A guard against the easy mistake and no boundary: whoever holds the socket can do far more than the three calls here.
	if socket := path.Clean(ep.socket); socket == "/var/run/docker.sock" || socket == "/run/docker.sock" {
		return nil, denied("changes do not go to the machine's Docker socket itself. Run marmot docker-proxy --level lifecycle in front of it")
	}
	for label, value := range target.Config.Labels {
		// Any value but true protects, so a slip in writing it never leaves a container open.
		if strings.EqualFold(label, labelTools) && !strings.EqualFold(strings.TrimSpace(value), "true") {
			return nil, denied("%s has the label %s, which keeps tools away from it", target.Name, labelTools)
		}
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

	if req.Tool != toolStop {
		if err := lenderRuns(target, all); err != nil {
			return nil, err
		}
	}

	if err := c.passes(ctx, verb.call); err != nil {
		return nil, err
	}

	// A restart of a container that is down only starts it, so nobody loses anything and the card says what it does.
	summary, effect := verb.title+" "+target.Name, req.Tool
	if req.Tool == toolRestart {
		summary += "; it is down for a moment"
		if slices.Contains(verbs[toolStart].from, target.State.Status) {
			summary, effect = target.Name+" is stopped; this starts it", toolStart
		} else if target.keepsCrashing(time.Now()) {
			// It must not read like the restart of one that runs: a no to that one would count for this one too.
			summary = "Restart " + target.Name + ", which keeps crashing"
		}
	}
	warnings, dependants := consequences(effect, target, all)
	after := "running"
	if req.Tool == toolStop {
		after = "exited"
	}
	plan := pluginsdk.ToolPlan{
		Target: "container/" + target.Name, TargetKind: kindContainer,
		Summary:      summary,
		Precondition: fingerprint(req.Tool, target, dependants), Warnings: warnings,
	}
	// Restarting one that is up leaves it as it was, so there is no change of state to show. One in a crash loop may well go on with it.
	if up := target.State.Status == "running" || target.State.Status == "restarting"; req.Tool != toolRestart || !up {
		plan.Before, plan.After = state(target.State.Status), state(after)
	}
	return &change{target: target, call: verb.call, plan: plan}, nil
}

func state(s string) json.RawMessage { return json.RawMessage(fmt.Sprintf(`{"state":%q}`, s)) }

// steadyAfter is how long a container that crashed has to run before it is no longer in a crash loop. Docker waits at most a minute between two tries.
const steadyAfter = 5 * time.Minute

// keepsCrashing holds for a crash loop between two tries and during one, when a container that takes a while to crash reads as running.
func (c *containerInfo) keepsCrashing(now time.Time) bool {
	return c.State.Status == "restarting" || c.State.Status == "running" && c.RestartCount > 0 && now.Sub(c.State.StartedAt) < steadyAfter
}

// nobody is what no container is called: Docker takes no name of one letter, and an ID has no z.
const nobody = "z"

// passes asks for a change of a container that does not exist, so that a filter that only lets reads through says so before somebody approves the real one. Docker answers that it does not know it and does nothing.
func (c *client) passes(ctx context.Context, call string) error {
	if err := c.post(ctx, nobody, call); !isNotFound(err) {
		return err
	}
	return nil
}

// lenderRuns refuses to start a container whose borrowed network or processes are not there, because Docker would stop it and then fail to start it.
func lenderRuns(target *containerInfo, all []*containerInfo) error {
	for _, ref := range []string{target.networkOf(), target.processesOf()} {
		if ref == "" {
			continue
		}
		i := slices.IndexFunc(all, func(o *containerInfo) bool { return o.is(ref) })
		if i < 0 {
			return refused("%s is tied to a container that no longer exists. Create it again on the Docker host, for example with docker compose up -d", target.Name)
		}
		if all[i].State.Status == "paused" {
			return refused("%s needs %s, which is paused. Unpause that one on the Docker host first", target.Name, all[i].Name)
		}
		if all[i].State.Status != "running" {
			return refused("%s needs %s, which is %s. Start that one first", target.Name, all[i].Name, all[i].State.Status)
		}
	}
	return nil
}

// consequences says who feels the change, in words for the person who approves it: those that need the container, and those that need them.
func consequences(tool string, target *containerInfo, all []*containerInfo) (warnings, dependants []string) {
	found := []*containerInfo{target}
	for i := 0; i < len(found); i++ {
		on := found[i]
		for _, o := range all {
			if holds(found, o) || !holds(needs(o, all), on) {
				continue
			}
			found = append(found, o)
			dependants = append(dependants, o.Name)
			who := fmt.Sprintf("%s (%s)", o.Name, o.State.Status)
			switch {
			case tool == toolStart:
			case i > 0:
				warnings = append(warnings, fmt.Sprintf("%s depends on %s, and so on %s", who, on.Name, target.Name))
			case on.is(o.processesOf()):
				warnings = append(warnings, fmt.Sprintf("%s shares the processes of %s and stops with it. It has to be started again once %s runs", who, on.Name, on.Name))
			case on.is(o.networkOf()):
				warnings = append(warnings, fmt.Sprintf("%s uses the network of %s and loses it. It needs a restart of its own once %s runs again", who, on.Name, on.Name))
			default:
				warnings = append(warnings, fmt.Sprintf("%s depends on %s", who, on.Name))
			}
		}
	}
	slices.Sort(dependants)
	if tool == toolStop && target.restartPolicy() == "always" {
		warnings = append(warnings, "Its restart policy is always, so it starts again when Docker or the machine restarts")
	}
	return warnings, dependants
}

// fingerprint binds a change to what its plan saw: this very container, up or down as it was, with the same others needing it. Its start time counts unless it is in a crash loop, where it moves by itself and a stop is wanted all the more.
func fingerprint(tool string, c *containerInfo, dependants []string) string {
	seen := []any{tool, c.ID, c.Image, c.restartPolicy(), slices.Contains(verbs[toolStop].from, c.State.Status), dependants}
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
		return nil, c.whyNot(ctx, ch, err)
	}
	name := ch.target.Name
	result := &pluginsdk.ToolResult{Target: ch.plan.Target, TargetKind: kindContainer, Before: ch.plan.Before, After: ch.plan.After}
	undo := map[string]string{toolStop: toolStart, toolStart: toolStop}[req.Tool]
	if undo != "" {
		result.Undo = &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"name": name}}
	}
	// The change is made, so from here on nothing is an error: what could not be seen is said.
	now, note, good := c.settle(ctx, ch.target.ID, req.Tool == toolStop)
	switch was := ch.target.State.Status; now {
	case "":
	case was:
		result.Before, result.After = nil, nil
	default:
		result.Before, result.After = state(was), state(now)
	}
	result.Summary = fmt.Sprintf("%s %s", name, note)
	if !good {
		result.Warnings = []string{result.Summary}
	}
	return result, nil
}

// whyNot adds the reason Docker noted on the container when a change failed.
func (c *client) whyNot(ctx context.Context, ch *change, err error) error {
	var e *apiError
	if !errors.As(err, &e) || (e.status != http.StatusInternalServerError && e.status != http.StatusConflict && e.status != http.StatusBadRequest) {
		return err
	}
	info, ierr := c.container(ctx, ch.target.ID)
	if ierr != nil || info.State.Error == "" {
		return err
	}
	return refused("Docker could not %s %s, which is %s now: %s", ch.call, ch.target.Name, info.State.Status, startError(info.State.Error))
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
