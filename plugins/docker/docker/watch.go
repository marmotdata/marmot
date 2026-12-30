package docker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	triggerTrouble = "container_trouble"

	conditionStopped   = "stopped"
	conditionLoop      = "crash_loop"
	conditionUnhealthy = "unhealthy"

	defaultForMinutes = 5
	maxForMinutes     = 240

	// A crash loop is at least loopRestarts restarts with no pause longer than loopPause between them. Docker waits up to a minute before it tries again.
	loopRestarts = 3
	loopPause    = 5 * time.Minute
	// loopFresh is how lately it must have restarted to be told: one that crashed while its project started and then held is fine.
	loopFresh = time.Minute
	// dockerStops is how long Docker takes at most to stop its containers before it stops itself.
	dockerStops = 15 * time.Second
	// goneFor is how long a removed container excuses those that need it. It ends, because a job that was done and removed between two looks is taken for one that is missing.
	goneFor = time.Hour
)

var (
	conditions = []string{conditionStopped, conditionLoop, conditionUnhealthy}

	// lookEvery is how often the containers themselves are read.
	lookEvery = 30 * time.Second
	// retryEvery is the least time between two tries to hear from Docker who stops a container.
	retryEvery = 3 * time.Second
	// holdFor is how long one call for events is held. A connection can die without a word, so what happened since a call began is only known once the next one is answered.
	holdFor = 30 * time.Second
	// giveUpAfter is how long Docker may be out of reach before a watch ends and says so. Marmot shows that on the pipeline and starts it again until it works.
	giveUpAfter = 30 * time.Second
	// answerWithin is how long Docker has to answer a call for events, and everything that a watch asks before it has begun. It is less than the 15 seconds after which Marmot takes a watch to be working.
	answerWithin = 10 * time.Second
)

// Triggers is the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerTrouble, Version: 1, Title: "Container in trouble",
		Description: "Fires once when a container has been in trouble for some minutes: it stopped by itself with an error, it keeps crashing and restarting, or its health check fails. A container that someone stopped is not reported, nor one that was already down when the watch began or went down while Docker could not be reached, nor one that only fails because another it depends on is down. It can fire again once the container has recovered.",
		Targets:     []pluginsdk.TargetKind{kindContainer},
		Conditions:  conditions,
		Params: []pluginsdk.ToolParam{
			{Name: "containers", Description: "Names of the containers or compose projects to watch. Defaults to all", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255, Pattern: containerParam.Pattern},
			{Name: "conditions", Description: "Kinds of trouble to report. Defaults to all", Type: pluginsdk.ParamEnumList, MaxItems: len(conditions), Enum: conditions},
			{Name: "for_minutes", Description: "How long the trouble has to last before it is reported. Defaults to 5, so that a project that is starting up is left in peace", Type: pluginsdk.ParamInt, Min: 1, Max: maxForMinutes},
		},
	}}
}

// Watch reads the containers over and over until ctx ends, and hears from Docker meanwhile who stops one. Once Docker has been out of reach for giveUpAfter it ends with the reason, and the watch that Marmot starts next goes on from what this one knew.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTrouble {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	starting, started := context.WithTimeout(ctx, answerWithin)
	defer started()
	_, _, c, err := open(starting, raw)
	if err != nil {
		return wireError(err)
	}
	defer c.close()
	ctx, stop := context.WithCancel(ctx)
	key := memoryKey(raw, params)
	w := s.memory.take(key)
	if w == nil {
		w = newWatch(params)
	}
	stops, hears, left := make(chan handStop), make(chan hearing), make(chan struct{})
	heard := w.heard
	go func() {
		defer close(left)
		c.follow(ctx, heard, stops, hears)
	}()
	defer func() {
		stop()
		<-left
	}()
	lost := func(err error) error {
		stop()
		<-left
		s.memory.keep(key, w)
		return wireError(err)
	}

	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	begun := false
	var looked time.Time
	var deaf error
	select {
	case h := <-hears:
		deaf = h.err
	case <-starting.Done():
		if ctx.Err() != nil {
			return nil
		}
		deaf = c.late()
	}
	for {
		err, began := deaf, time.Now()
		if err == nil {
			asking := ctx
			if !begun {
				asking = starting
			}
			var all []*containerInfo
			if all, err = c.everyService(asking); err == nil {
				back := !w.lostAt.IsZero()
				if back {
					w.forgive(all, w.lostAt.Add(-dockerStops))
					w.lostAt = time.Time{}
				}
				w.note(all, time.Now())
				// After a gap Docker first has to say who stopped what before it, so nothing is told until the next look.
				if !back {
					for _, ev := range w.tell(all, time.Now()) {
						if err := emit(ev); err != nil {
							return err
						}
					}
				}
				begun, looked = true, began
			} else if time.Since(began) >= answerWithin {
				began = silentSince(looked)
			}
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && (!begun || w.lostFor(giveUpAfter, began)):
			return lost(err)
		}
		for looking := false; !looking; {
			select {
			case <-ctx.Done():
				return nil
			case s := <-stops:
				w.asked[s.id], w.heard = s.at, s.at
			case h := <-hears:
				if deaf = h.err; deaf != nil && w.lostFor(giveUpAfter, h.sure) {
					return lost(deaf)
				}
			case <-tick.C:
				looking = true
			}
		}
	}
}

// handStop is somebody asking Docker to stop or kill a container, which no container says of itself.
type handStop struct {
	id string
	at time.Time
}

// hearing says whether Docker answers the call for events. If not, sure is until when nothing can have been missed.
type hearing struct {
	err  error
	sure time.Time
}

// silentSince is from when Docker counts as out of reach if it stopped answering without a word, at the earliest at t. What ends before that is taken for a part of the outage for as long as Docker takes to stop, which only a Docker that says goodbye does.
func silentSince(t time.Time) time.Time { return t.Add(dockerStops) }

// follow listens for containers being stopped until ctx ends, and says on hears whenever it can or cannot. Each call goes on from the last event, which Docker still has, so nothing is missed between two calls.
func (c *client) follow(ctx context.Context, since time.Time, stops chan<- handStop, hears chan<- hearing) {
	sure := time.Now()
	for ctx.Err() == nil {
		began, pause := time.Now(), retryEvery
		if err := c.listen(ctx, &since, stops, hears); err != nil {
			select {
			case hears <- hearing{err, sure}:
			case <-ctx.Done():
			}
		} else if time.Since(began) < holdFor {
			// The other side ended it, so it was there until now.
			sure = time.Now()
		} else {
			// The filter needs a moment to free the place. It is short, because another pipeline may be waiting for it.
			sure, pause = silentSince(began), retryEvery/60
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
	}
}

// listen holds one call for events open and moves since along with them. That the call ends is no error, only that it cannot begin or makes no sense.
func (c *client) listen(ctx context.Context, since *time.Time, stops chan<- handStop, hears chan<- hearing) error {
	ctx, cancel := context.WithTimeout(ctx, holdFor)
	defer cancel()
	begin := time.AfterFunc(answerWithin, cancel)
	body, err := c.open(ctx, "/events", url.Values{
		"since":   {strconv.FormatInt(since.Unix(), 10)},
		"filters": {`{"type":["container"],"event":["kill","stop"]}`},
	})
	if !begin.Stop() && err != nil {
		return c.late()
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	select {
	case hears <- hearing{}:
	case <-ctx.Done():
		return nil
	}
	lines := json.NewDecoder(io.LimitReader(body, maxAnswer))
	for {
		var e struct {
			Action string
			Actor  struct {
				ID         string
				Attributes struct {
					Signal string `json:"signal"`
				}
			}
			Time int64 `json:"timeNano"`
		}
		if err := lines.Decode(&e); err != nil {
			var syntax *json.SyntaxError
			var kind *json.UnmarshalTypeError
			if errors.As(err, &syntax) || errors.As(err, &kind) {
				return fmt.Errorf("GET /events: %w", errAnswer)
			}
			return nil
		}
		at := time.Unix(0, e.Time)
		*since = at
		// Other signals ask a program for something else, such as to read its settings again.
		if e.Action == "stop" || (e.Action == "kill" && slices.Contains([]string{"2", "3", "9", "15"}, e.Actor.Attributes.Signal)) {
			select {
			case stops <- handStop{e.Actor.ID, at}:
			case <-ctx.Done():
				return nil
			}
		}
	}
}

func (c *client) everyService(ctx context.Context) ([]*containerInfo, error) {
	items, err := c.containers(ctx)
	if err != nil {
		return nil, err
	}
	return c.inspectAll(ctx, services(items))
}

// history is what the watch remembers of one container between two looks.
type history struct {
	// oldEnd is when it had ended before the watch began, which is no news.
	oldEnd time.Time

	restarts     int
	inLoop       int
	loopSince    time.Time
	lastRestart  time.Time
	trouble      string
	troubleSince time.Time
	told         string
	started      time.Time
	// unwell says that others cannot count on it: it is in trouble, or down for whatever reason other than being done. wellSince is when that ended.
	unwell    bool
	wellSince time.Time
	// service is its compose project and service, and done says that it ended well by itself.
	service [2]string
	done    bool
	// without holds the IDs of those it needs by its compose file but already ran without when the watch began.
	without map[string]bool
}

type watch struct {
	containers []string
	conditions []string
	patience   time.Duration

	begun bool
	seen  map[string]*history
	asked map[string]time.Time
	// gone holds when the container of a compose service was removed while the watch looked on.
	gone map[[2]string]time.Time
	// heard is the time of the last stop, and lostAt is since when Docker is out of reach, zero while it is not.
	heard  time.Time
	lostAt time.Time
}

// lostFor notes that Docker is out of reach since then, unless it was already, and reports whether it has been for d.
func (w *watch) lostFor(d time.Duration, since time.Time) bool {
	if w.lostAt.IsZero() || since.Before(w.lostAt) {
		w.lostAt = since
	}
	return time.Since(w.lostAt) >= d
}

// memory holds the watches that ended because Docker was out of reach, by what they were asked. Two pipelines may ask the same, so there can be several of one.
type memory struct {
	mu      sync.Mutex
	watches map[[sha256.Size]byte][]*watch
}

// memoryKey is a digest, because the config can hold a key.
func memoryKey(raw pluginsdk.RawConfig, params map[string]any) [sha256.Size]byte {
	data, err := json.Marshal([]any{raw, params})
	if err != nil {
		panic(fmt.Sprintf("docker: encoding a config: %v", err))
	}
	return sha256.Sum256(data)
}

func (m *memory) keep(key [sha256.Size]byte, w *watch) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watches == nil {
		m.watches = map[[sha256.Size]byte][]*watch{}
	}
	m.watches[key] = append(m.watches[key], w)
}

func (m *memory) take(key [sha256.Size]byte) *watch {
	m.mu.Lock()
	defer m.mu.Unlock()
	known := m.watches[key]
	if len(known) == 0 {
		return nil
	}
	m.watches[key] = known[:len(known)-1]
	return known[len(known)-1]
}

func newWatch(params map[string]any) *watch {
	w := &watch{heard: time.Now(), conditions: conditions, patience: defaultForMinutes * time.Minute, seen: map[string]*history{}, asked: map[string]time.Time{}, gone: map[[2]string]time.Time{}}
	w.containers, _ = params["containers"].([]string)
	if c, _ := params["conditions"].([]string); len(c) > 0 {
		w.conditions = c
	}
	if n, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("for_minutes"); ok {
		w.patience = time.Duration(n) * time.Minute
	}
	return w
}

// look compares the containers with the last look and returns what is worth telling.
func (w *watch) look(all []*containerInfo, now time.Time) []pluginsdk.TriggerEvent {
	w.note(all, now)
	return w.tell(all, now)
}

func (w *watch) note(all []*containerInfo, now time.Time) {
	alive := map[string]bool{}
	for _, c := range all {
		alive[c.ID] = true
		h := w.seen[c.ID]
		if h == nil {
			h = &history{restarts: c.RestartCount}
			if !w.begun {
				h.oldEnd = c.State.FinishedAt
			} else {
				h.wellSince = now
			}
			w.seen[c.ID] = h
		}
		again := h.trouble == conditionStopped && !c.State.StartedAt.Equal(h.started)
		h.started = c.State.StartedAt
		if t := w.troubleOf(c, h, now); t != h.trouble || again {
			// One that ran and failed again between two looks is a new case.
			if again {
				h.told = ""
			}
			h.trouble, h.troubleSince = t, now
			if t == conditionLoop {
				h.troubleSince = h.loopSince
			}
		}
		// A loop is over once it has held for a while and bad health once it is good, so the same one is not told again because its count or its check began anew.
		if h.trouble == "" && (h.told != conditionLoop || now.Sub(h.lastRestart) > loopPause) && (h.told != conditionUnhealthy || c.health() == "healthy") {
			h.told = ""
		}
		unwell := h.trouble != "" || (c.State.Status == "exited" && (c.State.ExitCode != 0 || w.byHand(c)))
		if h.unwell && !unwell {
			h.wellSince = now
		}
		h.unwell = unwell
		h.done = c.State.Status == "exited" && !unwell
		h.service = serviceOf(c)
	}
	for id, h := range w.seen {
		if !alive[id] {
			if h.service[1] != "" && !h.done {
				w.gone[h.service] = now
			}
			delete(w.seen, id)
			delete(w.asked, id)
		}
	}

	for _, c := range all {
		h := w.seen[c.ID]
		delete(w.gone, h.service)
		for _, o := range needs(c, all) {
			switch {
			case !w.seen[o.ID].unwell:
				delete(h.without, o.ID)
			case !w.begun && c.State.Status == "running" && now.Sub(c.State.StartedAt) > w.patience && now.Sub(o.State.FinishedAt) > w.patience:
				if h.without == nil {
					h.without = map[string]bool{}
				}
				h.without[o.ID] = true
			}
		}
	}
	w.begun = true
}

func (w *watch) tell(all []*containerInfo, now time.Time) []pluginsdk.TriggerEvent {
	var out []pluginsdk.TriggerEvent
	for _, c := range all {
		h := w.seen[c.ID]
		if h.trouble == "" || h.told == h.trouble || now.Sub(h.troubleSince) < w.patience || !slices.Contains(w.conditions, h.trouble) || !w.covers(c) {
			continue
		}
		if h.trouble == conditionLoop && now.Sub(h.lastRestart) > loopFresh {
			continue
		}
		if w.follows(c, all, now) {
			continue
		}
		h.told = h.trouble
		out = append(out, h.event(c, now))
	}
	return out
}

// follows reports whether the trouble of a container may only be a consequence: something it needs, directly or through others, is down, or has not been well for as long as anything gets.
func (w *watch) follows(c *containerInfo, all []*containerInfo, now time.Time) bool {
	found := []*containerInfo{c}
	for i := 0; i < len(found); i++ {
		h := w.seen[found[i].ID]
		for _, service := range dependsOn(found[i].Config.Labels) {
			if at, ok := w.gone[[2]string{h.service[0], service}]; ok && now.Sub(at) < goneFor {
				return true
			}
		}
		for _, o := range needs(found[i], all) {
			if holds(found, o) || h.without[o.ID] {
				continue
			}
			if n := w.seen[o.ID]; n.unwell || now.Sub(n.wellSince) < w.patience {
				return true
			}
			found = append(found, o)
		}
	}
	return false
}

func serviceOf(c *containerInfo) [2]string {
	return [2]string{c.Config.Labels[labelProject], c.Config.Labels[labelService]}
}

// forgive takes every end since from as no news: while Docker could not be asked, nobody can tell whether a container failed, went down with Docker or was stopped by hand.
func (w *watch) forgive(all []*containerInfo, from time.Time) {
	for _, c := range all {
		if !c.State.FinishedAt.After(from) {
			continue
		}
		if w.seen[c.ID] == nil {
			w.seen[c.ID] = &history{restarts: c.RestartCount, wellSince: c.State.StartedAt}
		}
		w.seen[c.ID].oldEnd = c.State.FinishedAt
	}
}

// byHand reports whether somebody asked Docker to stop this run of a container.
func (w *watch) byHand(c *containerInfo) bool { return w.asked[c.ID].After(c.State.StartedAt) }

func (w *watch) covers(c *containerInfo) bool {
	return len(w.containers) == 0 || slices.Contains(w.containers, c.Name) || slices.Contains(w.containers, c.Config.Labels[labelProject])
}

func (w *watch) troubleOf(c *containerInfo, h *history, now time.Time) string {
	if more := c.RestartCount - h.restarts; more > 0 {
		if now.Sub(h.lastRestart) > loopPause {
			h.inLoop, h.loopSince = 0, now
		}
		h.inLoop, h.lastRestart = h.inLoop+more, now
	} else if more < 0 {
		// Somebody started it anew.
		h.inLoop = 0
	}
	h.restarts = c.RestartCount

	st := c.State
	switch {
	case st.Status == "exited" || st.Status == "dead":
		if (st.ExitCode != 0 || st.OOMKilled) && !st.FinishedAt.Equal(h.oldEnd) && !w.byHand(c) {
			return conditionStopped
		}
	case h.inLoop >= loopRestarts && now.Sub(h.lastRestart) <= loopPause:
		return conditionLoop
	case st.Status == "running" && c.health() == "unhealthy":
		return conditionUnhealthy
	}
	return ""
}

func (h *history) event(c *containerInfo, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition": h.trouble, "container": c.Name, "image": capText(c.Config.Image, pluginsdk.MaxTriggerFactLength),
		"state": c.State.Status, "restart_count": c.RestartCount, "minutes": int64(now.Sub(h.troubleSince).Minutes()),
	}
	if h.trouble == conditionStopped {
		facts["exit_code"], facts["killed_out_of_memory"] = c.State.ExitCode, c.State.OOMKilled
	}
	if p := c.Config.Labels[labelProject]; p != "" {
		facts["compose_project"] = capText(plainText(p), pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger: triggerTrouble, Target: pluginsdk.TriggerTarget{Kind: kindContainer, Name: c.Name},
		Facts: facts, ObservedAt: now, Fingerprint: pluginsdk.TriggerFingerprint(triggerTrouble, h.trouble, c.Name),
	}
}
