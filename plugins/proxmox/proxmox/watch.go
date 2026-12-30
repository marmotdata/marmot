package proxmox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	triggerTrouble = "guest_trouble"

	conditionStopped = "stopped"
	conditionBackup  = "backup_failed"

	defaultForMinutes = 5
	maxForMinutes     = 240

	// tasksBack is how far back tasks are read, since Proxmox lists them by when they began and a backup can take many hours.
	tasksBack = 24 * time.Hour
	// askedMargin is how long before a guest was last seen running a request to stop it may have ended, and lateMargin the same for one that failed: a guest may still do what it was asked after Proxmox gave up on it.
	askedMargin = time.Minute
	lateMargin  = 15 * time.Minute
	// missedLooks is how many looks in a row a node that is up may fail to list its tasks before it counts as away. The next list holds what was missed.
	missedLooks = 4
)

var (
	conditions = []string{conditionStopped, conditionBackup}

	// lookEvery is the pause between two looks.
	lookEvery = 30 * time.Second

	// stopTasks are the tasks after which a guest is meant to be down.
	stopTasks = []string{
		"qmstop", "vzstop", "qmshutdown", "vzshutdown", "hastop", "hashutdown", "qmsuspend", "vzsuspend", "qmrollback", "vzrollback",
		"qmrestore", "vzrestore", "qmdestroy", "vzdestroy", "qmtemplate", "vztemplate", "stopall", "suspendall",
	}
	// startTasks end what an earlier request to stop excuses.
	startTasks = []string{"qmstart", "vzstart", "qmreboot", "vzreboot", "qmresume", "vzresume"}
	// holdTasks take a guest down for a while and bring it back.
	holdTasks = []string{"qmreboot", "vzreboot", "qmigrate", "vzmigrate", "hamigrate", "migrateall", "vzdump", "qmstart", "vzstart", "hastart", "startall"}
)

// Triggers is the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerTrouble, Version: 1, Title: "Virtual machine or container in trouble",
		Description: "Fires once when a virtual machine or container has been down for some minutes and nobody asked Proxmox to stop it, and when a backup fails. Proxmox can't tell a crash from a shutdown inside the guest, so that is reported too. A guest that was already down when the watch began is not reported, nor one that went down with its node or while Proxmox could not be reached. It can fire again once the guest has run.",
		// A backup of several guests that fails is about the node it ran on.
		Targets:    []pluginsdk.TargetKind{kindGuest, kindNode},
		Conditions: conditions,
		Params: []pluginsdk.ToolParam{
			{Name: "guests", Description: "Numbers or names of the guests to watch. Defaults to all. With a list, a failed backup is reported only if it was of one of them alone", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
			{Name: "conditions", Description: "Kinds of trouble to report. Defaults to all", Type: pluginsdk.ParamEnumList, MaxItems: len(conditions), Enum: conditions},
			{Name: "for_minutes", Description: "How long a guest has to be down before it is reported. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxForMinutes},
		},
	}}
}

// Watch looks at the guests and tasks over and over until ctx ends. A look that fails later on is logged and tried again, so that what is known so far is not lost with it.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTrouble {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	set, err := parseConfig(raw)
	if err != nil {
		return err
	}
	c := newClient(set)
	c.timeout = toolTimeout
	defer c.close()

	w := newWatch(params)
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	failing := false
	for {
		sc, err := c.scene(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && !w.begun:
			return wireError(err)
		case err != nil:
			w.lost()
			if !failing {
				log.Warn().Err(err).Msg("Cannot watch Proxmox for now")
			}
		default:
			for _, ev := range w.look(sc, time.Now()) {
				if err := emit(ev); err != nil {
					return err
				}
			}
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// scene is what one look sees.
type scene struct {
	*cluster
	// tasks holds the tasks of each node that could be asked for them.
	tasks map[string][]task
}

func (c *client) scene(ctx context.Context) (*scene, error) {
	home, err := c.cluster(ctx)
	if err != nil {
		return nil, err
	}
	sc := &scene{cluster: home, tasks: map[string][]task{}}
	since := strconv.FormatInt(time.Now().Add(-tasksBack).Unix(), 10)
	for _, node := range home.nodes {
		if !home.online[node] {
			continue
		}
		var list []task
		err := c.get(ctx, path("nodes", node, "tasks"), url.Values{"source": {"all"}, "since": {since}, "limit": {strconv.Itoa(maxTasks)}}, &list)
		var e *apiError
		if errors.As(err, &e) || errors.Is(err, errTimeout) {
			// Without its tasks nobody can tell whether a guest was stopped on purpose, so the node counts as not seen.
			continue
		}
		if err != nil {
			return nil, err
		}
		sc.tasks[node] = list
	}
	return sc, nil
}

// history is what the watch remembers of one guest between two looks.
type history struct {
	lastRunning time.Time
	// downSince is when it was first seen down, and moves on while something else is still to be waited for.
	downSince time.Time
	// quiet says that its being down is no news, or was told.
	quiet bool
	// unseen says that it could not be looked at since.
	unseen bool
	// missed counts the looks in a row without the tasks of its node.
	missed int
	// start is the place of the last start that is taken into account.
	start int
}

// request is one to stop a guest: when it was seen, and its place in the order of all tasks.
type request struct {
	at    time.Time
	place int
}

type watch struct {
	guests     []string
	conditions []string
	patience   time.Duration

	begun bool
	seen  map[string]*history
	// done holds the tasks already seen as finished, by node. They are known by their IDs and not by their times, because the clocks of Proxmox and Marmot can differ.
	done map[string]map[string]bool
	// asked and askedInVain hold when a request to stop a guest, or all of a node, was last seen running or newly finished.
	asked, askedInVain map[string]request
	// started holds the place of the last start of each guest.
	started map[string]int
	// places keeps the order in which the tasks of each node were first seen, by their IDs.
	places map[string]map[string]int
	place  int
	// held holds when a task that brings a guest back, or works on several of a node, was last seen running.
	held map[string]time.Time
}

func newWatch(params map[string]any) *watch {
	w := &watch{
		conditions: conditions, patience: defaultForMinutes * time.Minute,
		seen: map[string]*history{}, done: map[string]map[string]bool{}, asked: map[string]request{}, askedInVain: map[string]request{}, started: map[string]int{}, places: map[string]map[string]int{}, held: map[string]time.Time{},
	}
	w.guests, _ = params["guests"].([]string)
	if c, _ := params["conditions"].([]string); len(c) > 0 {
		w.conditions = c
	}
	if n, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("for_minutes"); ok {
		w.patience = time.Duration(n) * time.Minute
	}
	return w
}

// lost notes that nothing could be looked at.
func (w *watch) lost() {
	for _, h := range w.seen {
		h.unseen = true
	}
}

// look compares the guests and tasks with the last look and returns what is worth telling.
func (w *watch) look(sc *scene, now time.Time) []pluginsdk.TriggerEvent {
	names := map[string]*resource{}
	for i := range sc.resources {
		if g := &sc.resources[i]; g.isGuest() {
			names[g.id()] = g
		}
	}
	var out []pluginsdk.TriggerEvent
	for _, node := range sc.nodes {
		if list, ok := sc.tasks[node]; ok {
			out = append(out, w.lookAtTasks(node, list, names, now)...)
		}
	}
	for id := range w.seen {
		if names[id] == nil {
			delete(w.seen, id)
		}
	}
	for i := range sc.resources {
		g := &sc.resources[i]
		if !g.isGuest() || bool(g.Template) {
			continue
		}
		h := w.seen[g.id()]
		if h == nil {
			// One that never ran under this watch is down for a reason of its own.
			h = &history{quiet: true, start: w.started[g.id()]}
			w.seen[g.id()] = h
		}
		if !sc.online[g.Node] || (g.Status != "running" && g.Status != "stopped") {
			h.unseen = true
			continue
		}
		if _, readable := sc.tasks[g.Node]; !readable {
			h.missed++
			h.unseen = h.unseen || h.missed > missedLooks
			continue
		}
		if w.isInTrouble(g, h, now) && w.covers(g) && slices.Contains(w.conditions, conditionStopped) {
			h.quiet = true
			out = append(out, event(conditionStopped, pluginsdk.TriggerTarget{Kind: kindGuest, Name: g.id()}, now, facts(g, map[string]any{
				"node": g.Node, "minutes": int64(now.Sub(h.downSince).Minutes()),
			})))
		}
		h.unseen, h.missed = false, 0
	}
	w.begun = true
	return out
}

// isInTrouble moves the history of one guest on and reports whether it has been down long enough, with nobody having asked for it.
func (w *watch) isInTrouble(g *resource, h *history, now time.Time) bool {
	last := w.started[g.id()]
	if g.Status == "running" {
		*h = history{lastRunning: now, start: last}
		return false
	}
	if last > h.start {
		// It ran, if only between two looks.
		*h = history{lastRunning: now, start: last}
	}
	switch {
	case h.quiet:
		return false
	case h.downSince.IsZero() && h.unseen:
		// It went down while nobody looked, so nobody can tell why.
		h.quiet = true
		return false
	case h.downSince.IsZero(), h.unseen:
		h.downSince = now
	}
	for _, key := range []string{g.id(), g.Node + "/"} {
		excuses := func(r request, margin time.Duration) bool {
			return r.place > w.started[g.id()] && r.at.After(h.lastRunning.Add(-margin))
		}
		if excuses(w.asked[key], askedMargin) || excuses(w.askedInVain[key], lateMargin) {
			h.quiet = true
			return false
		}
		if w.held[key].Equal(now) {
			h.downSince = now
		}
	}
	return now.Sub(h.downSince) >= w.patience
}

// lookAtTasks notes who asked for a guest to stop and returns the backups that failed since the last look.
func (w *watch) lookAtTasks(node string, list []task, names map[string]*resource, now time.Time) []pluginsdk.TriggerEvent {
	done := w.done[node]
	first := done == nil
	finished := map[string]bool{}
	places := map[string]int{}
	var out []pluginsdk.TriggerEvent
	// Proxmox lists the newest first, and here the order in which they began counts.
	list = slices.Clone(list)
	slices.Reverse(list)
	slices.SortStableFunc(list, func(a, b task) int { return cmp.Compare(a.Start, b.Start) })
	for i := range list {
		t := &list[i]
		runs := t.End == 0
		if !runs {
			finished[t.UPID] = true
			if first || done[t.UPID] {
				continue
			}
		}
		key := t.ID
		if key == "" {
			key = node + "/"
		}
		result, problem := t.result()
		place, known := w.places[node][t.UPID]
		if !known {
			w.place++
			place = w.place
		}
		places[t.UPID] = place
		switch {
		case slices.Contains(stopTasks, t.Type) && (runs || result != "failed"):
			w.asked[key] = request{now, place}
		case slices.Contains(stopTasks, t.Type):
			w.askedInVain[key] = request{now, place}
		case runs && slices.Contains(holdTasks, t.Type):
			w.held[key] = now
		}
		if !runs && result != "failed" && slices.Contains(startTasks, t.Type) {
			w.started[key] = max(w.started[key], place)
		}
		if !runs && t.Type == "vzdump" && result == "failed" && slices.Contains(w.conditions, conditionBackup) {
			if ev, ok := w.failedBackup(t.ID, node, problem, names, now); ok {
				out = append(out, ev)
			}
		}
	}
	w.done[node], w.places[node] = finished, places
	return out
}

func (w *watch) failedBackup(id, node, problem string, names map[string]*resource, now time.Time) (pluginsdk.TriggerEvent, bool) {
	if g := names[id]; g != nil {
		return event(conditionBackup, pluginsdk.TriggerTarget{Kind: kindGuest, Name: id}, now, facts(g, map[string]any{"node": node, "problem": problem})), w.covers(g)
	}
	// A node's name that could not be a target would end the watch.
	return event(conditionBackup, pluginsdk.TriggerTarget{Kind: kindNode, Name: node}, now, map[string]any{"node": node, "problem": problem}), len(w.guests) == 0 && taskWord.MatchString(node)
}

func (w *watch) covers(g *resource) bool {
	return len(w.guests) == 0 || slices.ContainsFunc(w.guests, func(asked string) bool {
		asked = strings.TrimSpace(asked)
		return asked == g.id() || strings.EqualFold(asked, g.Name)
	})
}

func facts(g *resource, more map[string]any) map[string]any {
	more["guest"], more["vmid"], more["kind"] = plainText(g.Name), int64(g.VMID), guestType(g.Type)
	return more
}

func event(condition string, target pluginsdk.TriggerTarget, now time.Time, facts map[string]any) pluginsdk.TriggerEvent {
	facts["condition"], facts["node"] = condition, plainText(facts["node"].(string))
	return pluginsdk.TriggerEvent{
		Trigger: triggerTrouble, Target: target, Facts: facts, ObservedAt: now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTrouble, condition, string(target.Kind), target.Name),
	}
}

// plainText makes a name fit for a fact: valid, on one line and short enough.
func plainText(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	for len(text) > pluginsdk.MaxTriggerFactLength {
		runes := []rune(text)
		text = string(runes[:len(runes)-1])
	}
	return text
}
