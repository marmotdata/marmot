package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	toolStart   = "start_guest"
	toolStop    = "stop_guest"
	toolRestart = "restart_guest"

	// protectTag on a guest in Proxmox keeps every tool away from it.
	protectTag     = "marmot-protect"
	privilegePower = "VM.PowerMgmt"

	// A guest has about a minute to shut down. Marmot gives a change two minutes in all, and what comes before and after needs its share. For a container Proxmox waits this long, and then as long again and 5 seconds more.
	shutdownSecondsVM = 65
	shutdownSecondsCT = 30
	taskTimeout       = 85 * time.Second
	// startAfter is what starting a container again gets at least, however long its shutdown took.
	startAfter = 15 * time.Second
	// settleChecks is how often a guest is looked at after a change, and steadyChecks how often in a row it has to run.
	settleChecks = 20
	steadyChecks = 4
	// startSlack is how far the start of the same run may seem to move, since Proxmox tells only for how many seconds it has run.
	startSlack = 10
)

// checkEvery is the pause between two looks at a task or a guest.
var checkEvery = time.Second

// ToolsConfig is what a change needs. Which guests may be changed is set in Proxmox, by what the token has rights on.
type ToolsConfig struct {
	Token       string `json:"token,omitempty" label:"API token for changes" description:"The whole of a second API token, such as root@pam!marmot-tools=secret, with the right VM.PowerMgmt on the guests that tools may start, stop and restart. Empty allows no changes." sensitive:"true"`
	MarmotGuest string `json:"marmot_guest,omitempty" label:"Guest Marmot runs in" description:"Number of the virtual machine or container that Marmot runs in, which is never changed. Enter - if it runs outside Proxmox. You can leave this empty until a change asks for it, unless the pipeline runs on a runner of your own, which can't see where Marmot runs."`
}

// verbs are the only changes there are: the last part of the call, and the state a guest has to be in. A container is restarted by two calls, because Proxmox's reboot kills one that is slow to shut down.
var verbs = map[string]struct{ call, title, from, after string }{
	toolStart:   {"start", "Start", "stopped", "running"},
	toolStop:    {"shutdown", "Shut down", "running", "stopped"},
	toolRestart: {"reboot", "Restart", "running", "running"},
}

var (
	errStale   = errors.New("the guest has changed since this was planned: plan it again")
	errRefused = errors.New("refused")
	errDenied  = errors.New("not allowed")
	// errFailed is for a change that was sent and didn't come out as planned, which must never look as if nothing was done.
	errFailed = errors.New("failed")
)

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func denied(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errDenied, fmt.Sprintf(format, args...))
}

func failed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errFailed, fmt.Sprintf(format, args...))
}

// guestState is what a guest is doing at this moment.
type guestState struct {
	Status string `json:"status"`
	// QMP tells a paused machine from a running one, which Status does not.
	QMP    string `json:"qmpstatus"`
	Lock   string `json:"lock"`
	Uptime number `json:"uptime"`
	HA     struct {
		Managed flag `json:"managed"`
	} `json:"ha"`
}

func (c *client) guestState(ctx context.Context, g *resource) (*guestState, error) {
	var out guestState
	return &out, c.get(ctx, path("nodes", g.Node, g.Type, g.id(), "status", "current"), nil, &out)
}

// change is one planned change with what it needs to run.
type change struct {
	plan  pluginsdk.ToolPlan
	guest *resource
	label string
	// started is when this run of the guest began.
	started int64
	// warn reads who feels the change, which only the person who approves it needs to know.
	warn func() []string
}

// planChange looks at the guest and at what stands in the way of the change. It only reads.
func (c *client) planChange(ctx context.Context, home *cluster, g *resource, tool string) (*change, error) {
	verb := verbs[tool]
	label := firstOf(g.Name, guestType(g.Type)) + " (" + g.id() + ")"
	if c.s.tools == nil {
		return nil, denied("changes need a second API token, and none is set. Make one in Proxmox with the right %s on the guests that tools may change, and enter it under Tools in the pipeline's settings", privilegePower)
	}
	if !home.online[g.Node] {
		return nil, refused("%s is on %s, which is down", label, g.Node)
	}
	conf, err := c.guestConfig(ctx, g)
	if err != nil {
		return nil, err
	}
	now, err := c.guestState(ctx, g)
	if err != nil {
		return nil, err
	}
	readAt := time.Now()
	for _, tag := range splitList(g.Tags) {
		// Any tag that begins like it counts, so a slip in writing it never leaves a guest open.
		if strings.HasPrefix(strings.ToLower(tag), protectTag) {
			return nil, denied("%s has the tag %s, which keeps tools away from it", label, tag)
		}
	}
	warnings, err := c.isMarmots(ctx, home, g, conf, now, label)
	if err != nil {
		return nil, err
	}
	switch {
	case bool(conf.Template || g.Template):
		return nil, refused("%s is a template, which never runs", label)
	case bool(now.HA.Managed) || (g.HAState != "" && g.HAState != "ignored"):
		return nil, refused("Proxmox's high availability looks after %s and would work against this. Change its requested state in Proxmox under Datacenter, HA", label)
	case now.Lock == "suspended":
		return nil, refused("%s is suspended to disk. Resume it in Proxmox", label)
	case now.Lock != "":
		return nil, refused("Proxmox has locked %s for a task, such as a backup or a snapshot. Wait until that is done", label)
	case now.Status == "running" && now.QMP != "" && now.QMP != "running":
		return nil, refused("%s is %s. Resume it in Proxmox first, because it can't shut down like this", label, plainWord(now.QMP))
	case now.Status != verb.from:
		return nil, refused("%s is %s, so there is nothing to %s", label, plainWord(now.Status), strings.ToLower(verb.title))
	}
	if err := c.mayChange(ctx, g, label); err != nil {
		return nil, err
	}

	ch := &change{guest: g, label: label}
	if now.Status == "running" {
		ch.started = readAt.Unix() - int64(now.Uptime)
	}
	ch.plan = pluginsdk.ToolPlan{
		Target: "guest/" + g.id(), TargetKind: kindGuest, Summary: verb.title + " " + label,
		Before: state(now.Status), After: state(verb.after),
		Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", now.Status, verb.after),
		Precondition: fingerprint(tool, g, conf.Digest) + "@" + strconv.FormatInt(ch.started, 10),
	}
	if tool != toolStart {
		ch.warn = func() []string { return append(warnings, c.consequences(ctx, home, g, conf, tool)...) }
	}
	return ch, nil
}

func state(s string) json.RawMessage { return json.RawMessage(fmt.Sprintf(`{"state":%q}`, s)) }

// plainWord keeps a state Proxmox gives to one plain word.
func plainWord(text string) string {
	if taskWord.MatchString(text) {
		return text
	}
	return "in a state the plugin doesn't know"
}

// isMarmots refuses the guest Marmot runs in, and one that may be it unless the settings name another. It returns what the person who approves has to know then.
func (c *client) isMarmots(ctx context.Context, home *cluster, g *resource, conf *guestConfig, now *guestState, label string) ([]string, error) {
	surely, perhaps := thisMachine().isIn(g, conf, now.Status)
	told := c.s.Tools.MarmotGuest
	switch {
	case surely || told == g.id():
		return nil, denied("%s is never changed by Marmot, because Marmot itself runs in it. Do it in Proxmox", label)
	case !perhaps && (told == "" || told == "-"):
		return nil, nil
	case told == "":
		return nil, denied("Marmot can't tell whether it runs in %s itself. Enter the number of the guest it runs in under Tools in the pipeline's settings, or - if it runs in none", label)
	case told == "-":
		return []string{"The settings say that Marmot runs outside Proxmox. If it runs in this guest, it goes down with it"}, nil
	}
	// A wrong number must not open the guest Marmot does run in. On a runner of your own it is all there is to go by.
	other, err := home.guest(told)
	if err != nil {
		return nil, denied("the settings say that Marmot runs in guest %s, but the token for reading sees none with that number. Correct it under Tools in the pipeline's settings, or let that token see the guest", told)
	}
	if home.online[other.Node] {
		if st, err := c.guestState(ctx, other); err != nil {
			return nil, err
		} else if st.Status == "running" && !perhaps {
			return nil, nil
		} else if st.Status == "running" {
			return []string{fmt.Sprintf("The settings say that Marmot runs in %s (%s). If it runs in this guest, it goes down with it", firstOf(other.Name, guestType(other.Type)), told)}, nil
		}
	}
	return nil, denied("the settings say that Marmot runs in guest %s, but that one isn't running. Correct it under Tools in the pipeline's settings", told)
}

// mayChange asks Proxmox what the second token may do to this guest, so that a change that would fail is never put before anyone.
func (c *client) mayChange(ctx context.Context, g *resource, label string) error {
	where := "/vms/" + g.id()
	var rights permissions
	if err := c.withTools().get(ctx, "/access/permissions", url.Values{"path": {where}}, &rights); err != nil {
		return err
	}
	if _, ok := rights[where][privilegePower]; !ok {
		return denied("the token %s may not change %s. In Proxmox give it a role with %s on %s", c.s.tools.name, label, privilegePower, where)
	}
	return nil
}

// consequences says who feels the change, in words for the person who approves it.
func (c *client) consequences(ctx context.Context, home *cluster, g *resource, conf *guestConfig, tool string) []string {
	var out []string
	in, err := c.inside(ctx, g, conf, true)
	var places []storageConfig
	if err == nil {
		err = c.get(ctx, "/storage", nil, &places)
	}
	if err != nil {
		out = append(out, "Whether a storage of Proxmox comes from this guest could not be read")
	}
	for _, p := range places {
		if p.Server == "" || (!slices.Contains(in.addresses, p.Server) && (joinName(in.hostName) == "" || joinName(p.Server) != joinName(in.hostName))) {
			continue
		}
		warning := fmt.Sprintf("The storage %s comes from this guest and is gone while it is down", p.Storage)
		for i := range home.resources {
			if r := &home.resources[i]; r.Type == "storage" && r.Storage == p.Storage && strings.Contains(r.Content, "images") {
				warning += ", with the disks other guests may have on it"
				break
			}
		}
		out = append(out, warning)
	}
	if g.Type == kindVM && !in.answered {
		out = append(out, "Its guest agent doesn't answer, so it shuts down only if the system in it reacts to the power button")
	}
	if tool == toolStop && bool(conf.OnBoot) {
		out = append(out, "It starts at boot, so it runs again when its node restarts")
	}
	return out
}

// fingerprint binds a change to what its plan saw: this guest on this node with these settings.
func fingerprint(tool string, g *resource, digest string) string {
	data, err := json.Marshal([]any{tool, g.Type, g.id(), g.Name, g.Node, digest})
	if err != nil {
		panic(fmt.Sprintf("proxmox: encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// sameRun compares two preconditions, whose starts of the same run can lie a few seconds apart.
func sameRun(a, b string) bool {
	seenA, startA, okA := strings.Cut(a, "@")
	seenB, startB, okB := strings.Cut(b, "@")
	x, errA := strconv.ParseInt(startA, 10, 64)
	y, errB := strconv.ParseInt(startB, 10, 64)
	return okA && okB && errA == nil && errB == nil && seenA == seenB && x-y <= startSlack && y-x <= startSlack
}

// makeChange plans again, refuses if anything differs, sends the one call, waits for its task and says what came of it.
func (c *client) makeChange(ctx context.Context, home *cluster, g *resource, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ch, err := c.planChange(ctx, home, g, req.Tool)
	if err != nil {
		return nil, err
	}
	if !sameRun(ch.plan.Precondition, req.Precondition) {
		return nil, errStale
	}
	deadline := time.Now().Add(taskTimeout)
	if req.Tool == toolRestart && g.Type == kindCT {
		err = c.restartContainer(ctx, ch, deadline)
	} else {
		err = c.do(ctx, ch, verbs[req.Tool].call, req.Tool, deadline)
	}
	if err != nil {
		return nil, err
	}

	result := &pluginsdk.ToolResult{Target: ch.plan.Target, TargetKind: kindGuest, Before: ch.plan.Before, After: ch.plan.After}
	if undo := map[string]string{toolStop: toolStart, toolStart: toolStop}[req.Tool]; undo != "" {
		result.Undo = &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"name": g.id()}}
	}
	// The change is made, so from here on nothing is an error: what could not be seen is said.
	now, note, good := c.settle(ctx, g, req.Tool)
	if now != "" {
		result.After = state(now)
	}
	result.Summary = ch.label + " " + note
	if !good {
		result.Warnings = []string{result.Summary}
	}
	return result, nil
}

// restartContainer shuts a container down and starts it. Once the first call is out it goes on even if nobody waits for the answer any more, because the container would stay down.
func (c *client) restartContainer(ctx context.Context, ch *change, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	var e *apiError
	if err := c.do(ctx, ch, verbs[toolStop].call, toolRestart, deadline); err != nil {
		if errors.Is(err, errFailed) || (errors.As(err, &e) && e.status < http.StatusInternalServerError) {
			return err
		}
		return fmt.Errorf("%s. If %s goes down, it stays down until someone starts it", err.Error(), ch.label)
	}
	if least := time.Now().Add(startAfter); deadline.Before(least) {
		deadline = least
	}
	err := c.do(ctx, ch, verbs[toolStart].call, toolStart, deadline)
	if err == nil {
		return nil
	}
	// Someone else may have started it, or the answer alone was lost.
	if now, stateErr := c.guestState(ctx, ch.guest); stateErr == nil && now.Status == "running" {
		return nil
	}
	if errors.Is(err, errFailed) || (errors.As(err, &e) && e.status < http.StatusInternalServerError) {
		return failed("%s was shut down for the restart, but starting it again did not work. Look at it and start it: %s", ch.label, err.Error())
	}
	return fmt.Errorf("%s was shut down for the restart, and whether it started again is not known. Read its status, and start it if it is down: %s", ch.label, err.Error())
}

// do sends one call and waits for its task.
func (c *client) do(ctx context.Context, ch *change, call, tool string, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	task, err := c.withTools().post(ctx, ch.guest, call)
	if errors.Is(err, errTimeout) {
		return fmt.Errorf("Proxmox did not answer in time, so %s may have been changed or not. Read its status before you try again", ch.label) //nolint:staticcheck // a sentence that starts with a name
	}
	if err != nil {
		return err
	}
	return c.await(ctx, ch, task, tool)
}

var taskID = regexp.MustCompile(`^UPID:[\x21-\x7e]{1,250}$`)

// post sends one of the three changes and returns the task Proxmox makes of it.
func (c *client) post(ctx context.Context, g *resource, call string) (string, error) {
	form := url.Values{}
	switch {
	case call == "start":
	case g.Type == kindVM && (call == "shutdown" || call == "reboot"):
		// Without forceStop, which is never sent, a guest that doesn't shut down in time is left running.
		form.Set("timeout", strconv.Itoa(shutdownSecondsVM))
	case g.Type == kindCT && call == "shutdown":
		form.Set("timeout", strconv.Itoa(shutdownSecondsCT))
	default:
		return "", refused("there is no change called %q", call)
	}
	var task string
	if err := c.send(ctx, http.MethodPost, path("nodes", g.Node, g.Type, g.id(), "status", call), nil, form, &task); err != nil {
		return "", err
	}
	if !taskID.MatchString(task) {
		return "", fmt.Errorf("Proxmox took the %s but named no task for it. Read the guest's status before you try again", call) //nolint:staticcheck // a sentence that starts with a name
	}
	return task, nil
}

// await waits for the task to end. How it ended is read with the token that made it, which may always read its own.
func (c *client) await(ctx context.Context, ch *change, id, tool string) error {
	var unread error
	for {
		var t struct {
			Status string `json:"status"`
			Exit   string `json:"exitstatus"`
		}
		// A look that fails is tried again, because the task goes on without it.
		unread = c.withTools().get(ctx, path("nodes", ch.guest.Node, "tasks", id, "status"), nil, &t)
		if unread == nil && t.Status == "stopped" {
			if t.Exit == "OK" || strings.HasPrefix(t.Exit, "WARNINGS") {
				return nil
			}
			return c.whyNot(context.WithoutCancel(ctx), ch, t.Exit, tool)
		}
		select {
		case <-ctx.Done():
			if unread != nil && !errors.Is(unread, errTimeout) {
				return fmt.Errorf("the change was sent to Proxmox, but how it went could not be read: %s. Read the guest's status before you try again", unread.Error())
			}
			return fmt.Errorf("Proxmox is still working on %s. Read its status before you try again", ch.label) //nolint:staticcheck // a sentence that starts with a name
		case <-time.After(checkEvery):
		}
	}
}

// whyNot gives a failed task's kind of problem and what the guest does now.
func (c *client) whyNot(ctx context.Context, ch *change, exit, tool string) error {
	doing := "what it does now could not be read"
	now, err := c.guestState(ctx, ch.guest)
	if err == nil {
		doing = "it is " + plainWord(now.Status) + " now"
	}
	if tool != toolStart && err == nil && now.Status == "running" && (strings.Contains(exit, "powerdown failed - got timeout") || strings.Contains(exit, "did not stop")) {
		later := ""
		if tool == toolRestart {
			later = ", and then it stays down until someone starts it"
		}
		return failed("%s didn't shut down within about a minute and still runs. It was asked to, so it may yet do it%s. If it hangs, stop it in Proxmox", ch.label, later)
	}
	return failed("Proxmox could not %s %s, and %s: %s", strings.ToLower(verbs[tool].title), ch.label, doing, taskProblem(exit))
}

// settle watches a guest after a change until it is clear how it went, and returns its state, a few words and whether all is well.
func (c *client) settle(ctx context.Context, g *resource, tool string) (now, note string, good bool) {
	steady, ran := 0, false
	for range settleChecks {
		st, err := c.guestState(ctx, g)
		if err != nil {
			return "", "was changed, but how it is now could not be read", false
		}
		now = plainWord(st.Status)
		switch {
		case tool == toolStop && now == "stopped":
			return now, "is shut down", true
		case tool == toolStop:
		case now == "running":
			ran = true
			if steady++; steady == steadyChecks {
				return now, "runs. Whether everything in it is up again, Proxmox can't tell", true
			}
		case ran || tool == toolStart:
			return now, "started and stopped again", false
		}
		select {
		case <-ctx.Done():
			return now, "was changed, but there was no time to see how it does", false
		case <-time.After(checkEvery):
		}
	}
	if tool == toolRestart {
		return now, "shut down and is not running again after some 20 seconds", false
	}
	return now, "is still " + now, false
}
