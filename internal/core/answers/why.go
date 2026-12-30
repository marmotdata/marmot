package answers

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/safetext"
)

// How the last run of something went, as its source tells it.
const (
	RunFailed  = "failed"
	RunStopped = "stopped"
	RunGoing   = "running"
)

// Run is the last run of a thing, for one that did not end well or hasn't ended.
type Run struct {
	State string `json:"state"`
	// At is when it ended, or began if it still runs. It is left out where the source doesn't say.
	At *time.Time `json:"at,omitempty"`
	// Error is what the source says went wrong, in its own words.
	Error string `json:"error,omitempty"`
} // @name AnswerRun

const maxErrorShown = 500

// climbed is what a walk against the stream met, in the order it did.
type climbed struct {
	all []node
	// below is the thing on the way back to the one asked about, by MRN
	below map[string]string
	at    map[string]node
}

// why looks for what went wrong on the way to a thing. A run that failed says what is wrong and not that it is the reason: whether the thing itself is late is not known here.
func (a *answering) why(ctx context.Context) error {
	with, more, err := a.partsOf(ctx, a.about)
	if err != nil {
		return err
	}
	if more {
		a.stopped = stoppedThings
	}
	up, err := a.climb(ctx, with)
	if err != nil {
		return err
	}
	a.used = up.all
	// Its own time, so that what is said of runs doesn't hang on what the walk met and left out
	a.until = time.Now().Add(a.limits.time / 2)
	runs, told, err := a.lastRuns(ctx, up.all)
	if err != nil {
		return err
	}

	if a.stopped == stoppedTime && !a.all {
		// It may have gone on what they may not see, and the line on each of their answers covers it
		a.stopped = ""
	}

	// What failed after something further up did is not where it began
	followed := map[string]bool{}
	for _, n := range up.all {
		if wrong(runs[n.id]) {
			for mrn := up.below[n.mrn]; mrn != ""; mrn = up.below[mrn] {
				followed[mrn] = true
			}
		}
	}
	var causes, after, going []node
	for _, n := range up.all {
		switch run := runs[n.id]; {
		case run == nil:
		case run.State == RunGoing:
			going = append(going, n)
		case followed[n.mrn]:
			after = append(after, n)
		default:
			causes = append(causes, n)
		}
	}
	a.Says = Sentence{Code: SaysWhy, Counts: map[string]Count{ListCauses: {len(causes), a.stopped != ""}, ListFailedAfter: {len(after), a.stopped != ""}, ListGoing: {len(going), a.stopped != ""}}}
	if len(causes) == 0 {
		a.Says.Code = SaysNoCause
	}
	for _, l := range []struct {
		code  string
		nodes []node
	}{{ListCauses, causes}, {ListFailedAfter, after}, {ListGoing, going}} {
		if a.list(l.code, l.nodes, a.stopped != ""); len(l.nodes) > 0 {
			for i, n := range l.nodes[:min(len(l.nodes), a.shown)] {
				a.Lists[len(a.Lists)-1].Things[i].Run = runs[n.id]
			}
		}
	}
	if len(causes) > 0 {
		var way []node
		for mrn := up.below[causes[0].mrn]; mrn != ""; mrn = up.below[mrn] {
			if up.below[mrn] != "" {
				way = append(way, up.at[mrn])
			}
		}
		a.list(ListWay, way, false)
	}
	if a.stopped != stoppedTime {
		a.withoutRuns(up.all, told)
	}

	by, cut, err := a.beside(ctx, with, fromSource, targetNeeds)
	if err != nil {
		return err
	}
	if by, err = a.whole(ctx, by, a.about); err != nil {
		return err
	}
	a.Says.Counts[ListNeededBy] = Count{len(by), cut}
	a.list(ListNeededBy, by, cut)
	return nil
}

func wrong(r *Run) bool { return r != nil && r.State != RunGoing }

// climb goes from some things to all that fills them or that they need. What holds a thing is met as well, as a run is often told of the pipeline and not of its step, but not what else is in there.
func (a *answering) climb(ctx context.Context, from []node) (*climbed, error) {
	up := &climbed{all: slices.Clone(from), below: map[string]string{}, at: map[string]node{}}
	for _, n := range from {
		up.at[n.mrn] = n
	}
	at := from
	for step := 0; len(at) > 0 && a.stopped != stoppedTime; step++ {
		var next []node
		meet := func(l link) bool {
			if _, met := up.at[l.far.mrn]; met {
				return true
			}
			if len(up.all)+len(next) >= a.limits.things {
				a.stopped = stoppedThings
				return false
			}
			a.rest(l)
			up.at[l.far.mrn], up.below[l.far.mrn] = l.far, l.near.mrn
			next = append(next, l.far)
			return true
		}
		err := a.links(ctx, at, fromTarget, relationsFor(targetNeeds, contains), false, func(l link) bool {
			if m := meaningOf(l.relation, l.far, l.near); m != targetNeeds && m != contains {
				return true
			}
			return meet(l)
		})
		if err == nil && a.stopped != stoppedThings {
			err = a.links(ctx, at, fromSource, relationsFor(sourceNeeds, sourceNeedsAll), false, func(l link) bool {
				if m := meaningOf(l.relation, l.near, l.far); m != sourceNeeds && m != sourceNeedsAll {
					return true
				}
				return meet(l)
			})
		}
		if errors.Is(err, errLate) {
			a.stopped = stoppedTime
		} else if err != nil {
			return nil, err
		}
		if step == a.limits.steps && len(next) > 0 {
			// One step further than told of, only to know whether there is one
			a.stopped = cmp.Or(a.stopped, stoppedSteps)
			break
		}
		up.all, at = append(up.all, next...), next
		if a.stopped == stoppedThings {
			break
		}
	}
	return up, nil
}

// FailedWords are what sources write, in small letters, when the last run of a job failed.
var FailedWords = []string{"fail", "failed", "failure", "error", "errored", "crashed", "timeout", "timed_out", "upstream_failed"}

// lastRuns reads how the last run of each thing went, by id, for those that did not end well or go on, and which have any. The newest run counts alone: one that went well makes good what failed before.
func (a *answering) lastRuns(ctx context.Context, of []node) (map[string]*Run, map[string]bool, error) {
	ids := make([]string, len(of))
	for i, n := range of {
		ids[i] = n.id
	}
	runs, told := map[string]*Run{}, map[string]bool{}
	var (
		id, state, words string
		at               *time.Time
		facets           []byte
	)
	// Several events of a run may share a moment, and then its end is the later one
	err := a.query(ctx, `
		SELECT u.id, r.event_type, r.event_time, r.run_facets FROM unnest($1::text[]) u(id) CROSS JOIN LATERAL (
			SELECT event_type, event_time, run_facets FROM run_history WHERE asset_id = u.id AND event_type <> 'OTHER'
			ORDER BY event_time DESC, event_type IN ('START', 'RUNNING'), id LIMIT 1) r`, []any{ids}, []any{&id, &state, &at, &facets}, func() {
		told[id] = true
		when := *at
		switch strings.ToUpper(state) {
		case "FAIL":
			runs[id] = &Run{State: RunFailed, At: &when, Error: shownError(asset.RunError(facets))}
		case "ABORT":
			runs[id] = &Run{State: RunStopped, At: &when, Error: shownError(asset.RunError(facets))}
		case "START", "RUNNING":
			runs[id] = &Run{State: RunGoing, At: &when}
		}
	})
	if err != nil && !errors.Is(err, errLate) {
		return nil, nil, err
	}
	if err == nil {
		// Some sources only send how the last run went, as a property
		err = a.query(ctx, `
			SELECT a.id, COALESCE(a.metadata->>'last_run_status', a.metadata->>'last_run_state'), COALESCE(a.metadata->>'last_run_message', ''), COALESCE(a.metadata->>'last_run_at', a.metadata->>'last_run_date', '')
			FROM assets a WHERE a.id = ANY($1) AND COALESCE(a.metadata->>'last_run_status', a.metadata->>'last_run_state', '') <> ''`, []any{ids}, []any{&id, &state, &words, &facets}, func() {
			if told[id] {
				return
			}
			told[id] = true
			run := &Run{}
			switch word := strings.ToLower(strings.TrimSpace(state)); {
			case slices.Contains(FailedWords, word):
				run.State, run.Error = RunFailed, shownError(words)
			case slices.Contains([]string{"abort", "aborted", "cancelled", "canceled", "stopped", "killed"}, word):
				run.State, run.Error = RunStopped, shownError(words)
			case slices.Contains([]string{"running", "started", "start"}, word):
				run.State = RunGoing
			default:
				return
			}
			if t, err := time.Parse(time.RFC3339, string(facets)); err == nil {
				run.At = &t
			}
			runs[id] = run
		})
	}
	if errors.Is(err, errLate) {
		a.stopped, err = stoppedTime, nil
	}
	return runs, told, err
}

// withoutRuns says of which sources no run is known here, since nothing found wrong there says little.
func (a *answering) withoutRuns(all []node, told map[string]bool) {
	has, lacks := map[string]bool{}, []string{}
	for _, n := range all {
		for _, p := range n.providers {
			has[p] = has[p] || told[n.id]
		}
	}
	for p, any := range has {
		if !any {
			lacks = append(lacks, p)
		}
	}
	if len(told) == 0 {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotRuns})
		return
	}
	slices.Sort(lacks)
	for _, p := range lacks[:min(len(lacks), maxRelationsTold)] {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotRuns, Source: shownWord(p)})
	}
}

func shownError(s string) string { return safetext.Truncate(safetext.Line(s), maxErrorShown) }

// name fills in the ids of all the answer names, what it says first being first: for a why that is the cause and the way from it.
func (a *Answer) name() {
	a.IDs = []string{}
	met := map[string]bool{}
	add := func(list []Thing) {
		for _, t := range list {
			if !met[t.ID] {
				met[t.ID] = true
				a.IDs = append(a.IDs, t.ID)
			}
		}
	}
	lists := slices.Clone(a.Lists)
	if a.Question == Why {
		for _, code := range []string{ListCauses, ListWay} {
			if i := slices.IndexFunc(lists, func(l List) bool { return l.Code == code }); i >= 0 {
				add(lists[i].Things)
			}
		}
	}
	add(a.About)
	for _, l := range lists {
		add(l.Things)
	}
}
