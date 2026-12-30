// Package answers counts across the catalog: what stops with a thing, what a thing is, where it is changed and what waits for it when it is installed. An answer is data and never prose, so that everything that shows one gives the same numbers, and nothing else in Marmot counts these.
package answers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/unrecorded"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Question is one of the things that can be asked about an asset.
type Question string

const (
	// Stops asks what stops working when a thing does.
	Stops Question = "stops"
	// What asks what a thing is and what it hangs together with.
	What Question = "what"
	// WhereChanged asks where a thing is changed, and not what changed lately.
	WhereChanged Question = "where_changed"
	// Waits asks what is installed after a thing.
	Waits Question = "waits"
	// Why asks what went wrong on the way to a thing.
	Why Question = "why"
)

// Questions are all that can be asked.
var Questions = []Question{Stops, What, WhereChanged, Waits, Why}

// What an answer says, each a sentence for whoever shows it to word.
const (
	SaysStops        = "stops"
	SaysStopsNothing = "stops_nothing"
	SaysIs           = "is"
	SaysChangedAt    = "changed_at"
	SaysWrittenBy    = "written_by"
	SaysNotKnown     = "change_not_known"
	SaysWaits        = "waits"
	SaysWaitsNothing = "waits_nothing"
	SaysWhich        = "which"
	SaysWhy          = "why"
	SaysNoCause      = "why_not_known"
)

// The lists of an answer.
const (
	ListStops       = "stops"
	ListPartly      = "partly"
	ListParts       = "parts"
	ListIn          = "in"
	ListInstalls    = "installs"
	ListInstalledBy = "installed_by"
	ListNeeds       = "needs"
	ListNeededBy    = "needed_by"
	ListAgents      = "agents"
	ListWatchedBy   = "watched_by"
	ListWatches     = "watches"
	ListDefinedIn   = "defined_in"
	ListWrittenBy   = "written_by"
	ListPipelines   = "pipelines"
	ListWaitsFirst  = "waits_first"
	ListWaitsThen   = "waits_then"
	ListWaitsFor    = "waits_for"
	ListWhich       = "which"
	// ListCauses are where something went wrong first, ListFailedAfter what went wrong after one of them, ListGoing what still runs and ListWay the things between the first cause and the one asked about.
	ListCauses      = "causes"
	ListFailedAfter = "failed_after"
	ListGoing       = "running"
	ListWay         = "way"
)

// What an answer did not look at.
const (
	// NotOnlyRead is on every answer: it knows only what Marmot has read.
	NotOnlyRead = "only_what_was_read"
	// NotAllSeen is on every answer to somebody who may not see everything, whether or not anything was left out: this counts what you may see and what could be read in time.
	NotAllSeen = "what_you_may_see"
	// NotFurther is where a walk ended before it had been everywhere.
	NotFurther = "stopped"
	// NotFollowed names a relation Marmot doesn't know, or none when the sender's word for it is no name.
	NotFollowed = "relation"
	// NotLately is a source that hasn't been read for longer than its schedule allows.
	NotLately = "not_read_lately"
	// NotAcross says that something here is linked to a thing of another source and that this link wasn't followed.
	NotAcross = "other_sources"
	// NotRecorded is something people ask of such a thing that its source doesn't tell Marmot, so that none found is not none.
	NotRecorded = "not_recorded"
	// NotRuns is a source of which no run is known among what was looked at, or all of them where none is named.
	NotRuns = "no_run_results"
)

const (
	maxNameShown     = 300
	maxWordShown     = 100
	maxRelationsTold = 10
	// DefaultShown and MaxShown are how many things a list names; its count is of all.
	DefaultShown = 20
	MaxShown     = 500
)

// Thing is an asset an answer names.
type Thing struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Source string `json:"source,omitempty"`
	// Lost and Of say how many of its parts are lost, for something that lost only some.
	Lost int    `json:"lost,omitempty"`
	Of   *Count `json:"of,omitempty"`
	// Address is where a repository is, without anything that could be a secret in it.
	Address string `json:"address,omitempty"`
	// Run is how its last run went, in an answer to why.
	Run *Run `json:"run,omitempty"`
} // @name AnswerThing

// Count is a number of things. With more set there are more than that.
type Count struct {
	N    int  `json:"n"`
	More bool `json:"more,omitempty"`
} // @name AnswerCount

// List is some of the things an answer counted. Its order is always the same.
type List struct {
	Code   string  `json:"code"`
	Total  Count   `json:"total"`
	Things []Thing `json:"things"`
} // @name AnswerList

// Sentence is what an answer says, as a code and the numbers in it.
type Sentence struct {
	Code   string           `json:"code"`
	Counts map[string]Count `json:"counts"`
} // @name AnswerSentence

// Known is where an answer comes from.
type Known struct {
	// How is "read" for what a pipeline of this server read and "told" for what somebody sent.
	How string `json:"how"`
	// Source is the plugin that read it.
	Source string `json:"source,omitempty"`
	// Day is the last day it was read or sent.
	Day string `json:"day"`
} // @name AnswerSource

// NotLooked is something an answer did not look at.
type NotLooked struct {
	Code string `json:"code"`
	// At is what a walk ran out of: things, steps or time.
	At string `json:"at,omitempty"`
	// Relation is the name of a relation that wasn't followed.
	Relation string `json:"relation,omitempty"`
	// What isn't recorded: watched_by, reached_at, called_by, used_by or deployed_to.
	What   string `json:"what,omitempty"`
	Source string `json:"source,omitempty"`
	Day    string `json:"day,omitempty"`
} // @name AnswerNotLooked

// Next is a question that follows from an answer.
type Next struct {
	Question Question `json:"question"`
	About    string   `json:"about"`
} // @name AnswerNext

// Answer is the answer to one question. Without about it asks which of the things in its list is meant.
type Answer struct {
	Question Question `json:"question"`
	// About is what the answer is about, the outermost first when several things of one name belong together.
	About     []Thing     `json:"about"`
	Says      Sentence    `json:"says"`
	Lists     []List      `json:"lists"`
	Known     []Known     `json:"known"`
	NotLooked []NotLooked `json:"not_looked_at"`
	Next      []Next      `json:"next"`
	// IDs are of all the things named here, once each and what matters most first, so that a page can show them.
	IDs []string `json:"ids"`
} // @name Answer

// ErrQuestion is a question that is none of these.
var ErrQuestion = errors.New("no such question")

// NotFound is returned for something the viewer can't see just as for something that isn't there.
type NotFound struct {
	// Near are visible things whose name is close to the one asked for. None of them is what was asked about.
	Near []Thing
}

func (*NotFound) Error() string { return "nothing here is called that" }

type limits struct {
	things, steps, page int
	time                time.Duration
}

// Service answers questions about the catalog.
type Service struct {
	db      *pgxpool.Pool
	sight   sight.Sight
	roles   sight.Roles
	signals *assetsignal.Service
	between *assetlinks.Service
	turns   *turns
	limits  limits
}

// New returns a service that tells each viewer what they may see.
func New(db *pgxpool.Pool, sees sight.Sight, roles sight.Roles) *Service {
	return &Service{db: db, sight: sees, roles: roles, signals: assetsignal.New(db), between: assetlinks.New(db, sees), turns: newTurns(4, 1, 2*time.Second), limits: limits{things: 5000, steps: 8, page: 1000, time: 2 * time.Second}}
}

// Ask answers a question about a thing given by its id, its MRN or its name. Each list names at most shown things. It returns *NotFound when there is no such thing for the viewer, and ErrBusy when too much is being asked at once.
func (s *Service) Ask(ctx context.Context, viewer auth.Principal, q Question, about string, shown int) (*Answer, error) {
	if !slices.Contains(Questions, q) {
		return nil, ErrQuestion
	}
	may, err := sight.May(ctx, s.roles, viewer, "assets", "view")
	if err != nil {
		return nil, err
	}
	if !may {
		return nil, &NotFound{}
	}
	done, err := s.turns.take(ctx, callerOf(ctx, viewer))
	if err != nil {
		return nil, err
	}
	defer done()

	r := &reader{between: s.between, linked: map[string]bool{}, linksOf: map[string][]assetlinks.Link{}, viewer: viewer, visitor: sight.IsVisitor(viewer), limits: s.limits, until: time.Now().Add(s.limits.time)}
	if r.all, err = s.sight.SeesEverything(ctx, viewer); err != nil {
		return nil, fmt.Errorf("asking what somebody may see: %w", err)
	}
	if r.agents, err = sight.May(ctx, s.roles, viewer, "tasks", "view"); err != nil {
		return nil, err
	}
	r.sees = func(ctx context.Context, ids []string) (map[string]bool, error) {
		return s.sight.Sees(ctx, viewer, ids)
	}

	a := &answering{reader: r, shown: min(max(shown, 1), MaxShown), Answer: Answer{Question: q, About: []Thing{}, Says: Sentence{Counts: map[string]Count{}}, Lists: []List{}, Known: []Known{}, NotLooked: []NotLooked{}, Next: []Next{}}}
	if err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r.tx = tx
		return a.answer(ctx, about)
	}); err != nil {
		if errors.Is(err, errLate) {
			return nil, ErrBusy
		}
		return nil, err
	}
	if len(a.About) > 0 {
		if err := a.stale(ctx, s.signals); err != nil {
			return nil, err
		}
	}
	a.name()
	return &a.Answer, nil
}

// answering is an answer while it is worked out.
type answering struct {
	*reader
	Answer
	shown int
	about []node
	// used is everything the answer rests on
	used    []node
	stopped string
	// lastRead is when a pipeline last read each asset, by its id
	lastRead map[string]lastRead
}

type lastRead struct {
	source string
	at     time.Time
}

func (a *answering) answer(ctx context.Context, about string) error {
	found, ask, near, err := a.find(ctx, about)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return &NotFound{Near: things(near)}
	}
	if ask {
		more := len(found) > maxNamesakes
		found = found[:min(len(found), maxNamesakes)]
		a.Says = Sentence{Code: SaysWhich, Counts: map[string]Count{ListWhich: {N: len(found), More: more}}}
		a.list(ListWhich, found, more)
		a.gaps()
		return nil
	}
	a.about, a.About, a.used = found, things(found), slices.Clone(found)
	switch a.Question {
	case Stops:
		err = a.stops(ctx)
	case What:
		err = a.what(ctx)
	case WhereChanged:
		err = a.changed(ctx)
	case Waits:
		err = a.waits(ctx)
	case Why:
		err = a.why(ctx)
	}
	if err != nil {
		return err
	}
	// What follows says how the answer is known, which is worth a little time of its own
	a.until = time.Now().Add(a.limits.time / 2)
	a.gaps()
	if err := a.known(ctx); err != nil && !errors.Is(err, errLate) {
		return err
	}
	if err := a.unfollowed(ctx); err != nil && !errors.Is(err, errLate) {
		return err
	}
	for _, q := range Questions {
		if q != a.Question {
			a.Next = append(a.Next, Next{q, found[0].id})
		}
	}
	return nil
}

func (a *answering) stops(ctx context.Context) error {
	around, err := a.holding(ctx, a.about)
	if err != nil {
		return err
	}
	s, err := a.spreadFrom(ctx, a.about, around)
	if err != nil {
		return err
	}
	a.stopped = s.stopped
	var stops, parts []node
	for _, m := range s.reached {
		switch {
		case around[m.mrn]:
			continue
		case m.own:
			parts = append(parts, m.node)
		case m.told:
			stops = append(stops, m.node)
		}
		a.used = append(a.used, m.node)
	}
	partly := make([]Thing, 0, len(s.partly))
	for _, p := range s.partly {
		if around[p.mrn] {
			continue
		}
		t := thing(p.node)
		t.Lost, t.Of = p.lost, &p.total
		partly = append(partly, t)
	}
	more := s.stopped != ""
	a.Says = Sentence{Code: SaysStops, Counts: map[string]Count{ListStops: {len(stops), more}, ListPartly: {len(partly), more}, ListParts: {len(parts), more}}}
	if len(stops)+len(partly) == 0 && !more {
		a.Says.Code = SaysStopsNothing
	}
	a.list(ListStops, stops, more)
	if len(partly) > 0 {
		a.Lists = append(a.Lists, List{Code: ListPartly, Total: Count{len(partly), more}, Things: partly[:min(len(partly), a.shown)]})
	}
	a.list(ListParts, parts, more)
	own := append(slices.Clone(a.about), parts...)
	installed, cut, err := a.beside(ctx, own, fromSource, installs, origin)
	if err != nil {
		return err
	}
	a.list(ListInstalls, installed, cut)
	first, then, stopped, err := a.waitsFor(ctx, own, fromSource)
	if err != nil {
		return err
	}
	a.list(ListWaitsFirst, first, stopped != "" && len(then) == 0)
	a.list(ListWaitsThen, then, stopped != "")
	return nil
}

func (a *answering) what(ctx context.Context) error {
	around, err := a.holding(ctx, a.about)
	if err != nil {
		return err
	}
	in := func(code string, whole bool, reads ...func() ([]node, bool, error)) error {
		var found []node
		var more bool
		for _, read := range reads {
			got, cut, err := read()
			if err != nil {
				return err
			}
			found, more = append(found, got...), more || cut
		}
		var err error
		if whole {
			if found, err = a.whole(ctx, found, a.about); err != nil {
				return err
			}
		}
		if code == ListNeeds || code == ListNeededBy {
			found = slices.DeleteFunc(found, func(n node) bool { return around[n.mrn] })
		}
		if more {
			a.stopped = cmp.Or(a.stopped, stoppedThings)
		}
		if code != ListInstalls && code != ListInstalledBy {
			a.used = append(a.used, found...)
		}
		a.Says.Counts[code] = Count{len(found), more}
		a.list(code, found, more)
		return nil
	}
	near := func(at []node, from side, want ...meaning) func() ([]node, bool, error) {
		return func() ([]node, bool, error) { return a.beside(ctx, at, from, want...) }
	}
	// What reads a table in a schema needs the schema
	with, more, err := a.partsOf(ctx, a.about)
	if err != nil {
		return err
	}
	if more {
		a.stopped = stoppedThings
	}
	a.used = slices.Clone(with)
	a.Says.Code = SaysIs
	return errors.Join(
		in(ListIn, false, near(a.about, fromTarget, contains)),
		in(ListParts, false, near(a.about, fromSource, contains)),
		in(ListInstalledBy, false, near(a.about, fromTarget, installs)),
		in(ListInstalls, false, near(a.about, fromSource, installs)),
		in(ListNeeds, true, near(with, fromTarget, targetNeeds, origin), near(with, fromSource, sourceNeeds, sourceNeedsAll)),
		in(ListNeededBy, true, near(with, fromSource, targetNeeds, origin), near(with, fromTarget, sourceNeeds, sourceNeedsAll)),
		a.watching(ctx, ListWatchedBy, with, fromSource),
		a.watching(ctx, ListWatches, a.about, fromTarget),
		a.lookedAt(ctx, with),
	)
}

// watching lists the dashboards and alert rules that watch a thing, or what one of those watches, where there are any.
func (a *answering) watching(ctx context.Context, code string, at []node, from side) error {
	return a.others(ctx, code, at, from, watchedBy, func(node) bool { return true })
}

// lookedAt lists the agents that looked at a thing, for those who may see agents. Who queried it is not told.
func (a *answering) lookedAt(ctx context.Context, at []node) error {
	if !a.agents {
		return nil
	}
	return a.others(ctx, ListAgents, at, fromSource, agentLookup, func(n node) bool { return strings.EqualFold(n.kind, "Agent") })
}

// others lists what one relation joins to some things, without a word where there is nothing.
func (a *answering) others(ctx context.Context, code string, at []node, from side, relation string, is func(node) bool) error {
	seen := map[string]bool{}
	var found []node
	more := false
	err := a.links(ctx, at, from, []string{relation}, false, func(l link) bool {
		if seen[l.far.mrn] || !is(l.far) {
			return true
		}
		if more = len(found) == a.limits.things; more {
			return false
		}
		seen[l.far.mrn] = true
		found = append(found, l.far)
		return true
	})
	if errors.Is(err, errLate) {
		more, err = a.all, nil
	}
	if len(found) > 0 {
		a.Says.Counts[code] = Count{len(found), more}
		a.list(code, found, more)
	}
	return err
}

func (a *answering) changed(ctx context.Context) error {
	// What installs it, and what installs that, up to what they are installed from. A pod is changed where its deployment is.
	var managers, origins []node
	met := map[string]bool{}
	for _, n := range a.about {
		met[n.mrn] = true
	}
	fresh := func(nodes []node) []node {
		return slices.DeleteFunc(nodes, func(n node) bool {
			was := met[n.mrn]
			met[n.mrn] = true
			return was
		})
	}
	at := a.about
	more := false
	for level := 0; level < maxClimb && len(at) > 0; level++ {
		by, cutBy, err := a.beside(ctx, at, fromTarget, installs)
		if err != nil {
			return err
		}
		from, cutFrom, err := a.beside(ctx, at, fromTarget, origin)
		if err != nil {
			return err
		}
		by, from = fresh(by), fresh(from)
		more = more || cutBy || cutFrom
		if len(managers)+len(origins)+len(by)+len(from) == 0 {
			if at, _, err = a.beside(ctx, at, fromTarget, contains); err != nil {
				return err
			}
			// What installs a namespace doesn't install what others put in it
			at = slices.DeleteFunc(fresh(at), func(n node) bool { return strings.EqualFold(n.kind, "Namespace") })
			continue
		}
		managers, origins = append(managers, by...), append(origins, from...)
		at = slices.Concat(by, from)
	}
	// Nobody changes a thing in the repository its chart comes from
	origins = slices.DeleteFunc(origins, func(n node) bool {
		return !strings.EqualFold(n.kind, "Repository") && !strings.EqualFold(n.kind, "GitRepository")
	})
	writers, cut, err := a.beside(ctx, a.about, fromTarget, targetNeeds)
	if err != nil {
		return err
	}
	jobs, err := a.writes(ctx, writers)
	if err != nil {
		return err
	}
	if more || cut {
		a.stopped = stoppedThings
	}
	a.used = append(append(append(a.used, managers...), origins...), jobs...)

	a.Says.Counts = map[string]Count{ListInstalledBy: {len(managers), more}, ListDefinedIn: {len(origins), more}, ListWrittenBy: {len(jobs), cut}}
	switch {
	case len(managers)+len(origins) > 0:
		a.Says.Code = SaysChangedAt
	case len(jobs) > 0:
		a.Says.Code = SaysWrittenBy
	default:
		a.Says.Code = SaysNotKnown
	}
	a.list(ListInstalledBy, managers, more)
	if err := a.listOrigins(ctx, origins, more); err != nil {
		return err
	}
	a.list(ListWrittenBy, jobs, cut)
	return a.pipelines(ctx)
}

// writes keeps the things that write what is asked about, out of all that it needs.
func (a *answering) writes(ctx context.Context, needed []node) ([]node, error) {
	is := map[string]bool{}
	if len(needed) == 0 {
		return nil, nil
	}
	err := a.links(ctx, a.about, fromTarget, []string{"PRODUCES", "CREATES"}, false, func(l link) bool {
		is[l.far.mrn] = true
		return len(is) <= a.limits.things
	})
	if err != nil && !errors.Is(err, errLate) {
		return nil, err
	}
	return slices.DeleteFunc(needed, func(n node) bool { return !is[n.mrn] }), nil
}

// listOrigins lists what a thing is installed from, with the address of each to people who have signed in.
func (a *answering) listOrigins(ctx context.Context, origins []node, more bool) error {
	a.list(ListDefinedIn, origins, more)
	if len(origins) == 0 || a.visitor {
		return nil
	}
	list := a.Lists[len(a.Lists)-1].Things
	at := map[string]int{}
	ids := make([]string, len(list))
	for i, t := range list {
		at[t.ID], ids[i] = i, t.ID
	}
	var id, url string
	err := a.query(ctx, `SELECT id, metadata->>'url' FROM assets WHERE id = ANY($1) AND jsonb_typeof(metadata->'url') = 'string'`, []any{ids}, []any{&id, &url}, func() {
		list[at[id]].Address = actions.ShownURL(url)
	})
	if errors.Is(err, errLate) {
		return nil
	}
	return err
}

// pipelines names the pipelines that read a thing, for those who may see pipelines.
func (a *answering) pipelines(ctx context.Context) error {
	if a.visitor || !a.viewer.HasPermission("ingestion", "view") {
		return nil
	}
	ids := make([]string, len(a.about))
	for i, n := range a.about {
		ids[i] = n.id
	}
	found := []Thing{}
	var t Thing
	err := a.query(ctx, `SELECT DISTINCT s.id::text, s.name, s.plugin_id FROM asset_schedules l JOIN ingestion_schedules s ON s.id = l.schedule_id WHERE l.asset_id = ANY($1) ORDER BY s.name, s.id::text`, []any{ids}, []any{&t.ID, &t.Name, &t.Source}, func() {
		found = append(found, Thing{ID: t.ID, Name: shownName(t.Name), Type: "Pipeline", Source: shownWord(t.Source)})
	})
	if errors.Is(err, errLate) {
		return nil
	}
	if len(found) > 0 {
		a.Lists = append(a.Lists, List{Code: ListPipelines, Total: Count{N: len(found)}, Things: found[:min(len(found), a.shown)]})
	}
	return err
}

func (a *answering) waits(ctx context.Context) error {
	own, cut, err := a.partsOf(ctx, a.about)
	if err != nil {
		return err
	}
	first, then, stopped, err := a.waitsFor(ctx, own, fromSource)
	if err != nil {
		return err
	}
	before, further, stoppedBefore, err := a.waitsFor(ctx, own, fromTarget)
	if err != nil {
		return err
	}
	before = append(before, further...)
	a.stopped = cmp.Or(stopped, stoppedBefore)
	if cut {
		a.stopped = cmp.Or(a.stopped, stoppedThings)
	}
	cut = stoppedBefore != ""
	a.used = append(append(append(a.used, first...), then...), before...)
	a.Says = Sentence{Code: SaysWaits, Counts: map[string]Count{ListWaitsFirst: {len(first), stopped != "" && len(then) == 0}, ListWaitsThen: {len(then), stopped != ""}, ListWaitsFor: {len(before), cut}}}
	if len(first) == 0 && stopped == "" {
		a.Says.Code = SaysWaitsNothing
	}
	a.list(ListWaitsFirst, first, stopped != "" && len(then) == 0)
	a.list(ListWaitsThen, then, stopped != "")
	a.list(ListWaitsFor, before, cut)
	if len(first)+len(before) == 0 {
		// The order is between the things that install, so what installs this one is where to ask on
		by, more, err := a.beside(ctx, a.about, fromTarget, installs)
		if err != nil {
			return err
		}
		a.list(ListInstalledBy, by, more)
		for _, n := range by[:min(len(by), 3)] {
			a.Next = append(a.Next, Next{Waits, n.id})
		}
	}
	return nil
}

// gaps says what the answer didn't look at, which for somebody who may not see everything is the same on each.
func (a *answering) gaps() {
	a.NotLooked = append(a.NotLooked, NotLooked{Code: NotOnlyRead})
	if !a.all {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotAllSeen})
	} else if a.stopped != "" {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotFurther, At: a.stopped})
	}
	if a.Question == Stops || a.Question == What {
		told := map[string]bool{}
		for _, n := range a.about {
			for _, what := range unrecorded.Of(n.providers, n.kind) {
				if !told[what] {
					told[what] = true
					a.NotLooked = append(a.NotLooked, NotLooked{Code: NotRecorded, What: what})
				}
			}
		}
	}
}

// unfollowed names the relations that Marmot doesn't know between things the viewer sees, and says when something here is linked to a thing of another source.
func (a *answering) unfollowed(ctx context.Context) error {
	names, nameless := []string{}, false
	for _, from := range []side{fromSource, fromTarget} {
		if err := a.links(ctx, a.used, from, knownRelations(), true, func(l link) bool {
			if name := l.relation; !plainName.MatchString(name) {
				nameless = true
			} else if !slices.Contains(names, name) {
				names = append(names, name)
			}
			return len(names) < maxRelationsTold
		}); err != nil {
			return err
		}
	}
	slices.Sort(names)
	for _, name := range names {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotFollowed, Relation: name})
	}
	if nameless {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotFollowed})
	}
	return a.notAcross(ctx)
}

// notAcross says that something here is linked to a thing of another source and that wasn't followed, as what the link means isn't known or as there are very many. Somebody who may not see everything is only told of the first, as the second may be about what is hidden.
func (a *answering) notAcross(ctx context.Context) error {
	left := a.leftLinks && a.all
	for _, from := range []side{fromSource, fromTarget} {
		if left {
			break
		}
		if err := a.links(ctx, a.used, from, []string{leadsTo}, false, func(link) bool {
			left = true
			return false
		}); err != nil {
			return err
		}
	}
	if left || a.leftLinks && a.all {
		a.NotLooked = append(a.NotLooked, NotLooked{Code: NotAcross})
	}
	return nil
}

const day = "2006-01-02"

// known says who read what the answer rests on, and when, from the server's own rows.
func (a *answering) known(ctx context.Context) error {
	ids := make([]string, len(a.used))
	for i, n := range a.used {
		ids[i] = n.id
	}
	a.lastRead = map[string]lastRead{}
	var (
		id, source string
		at         time.Time
		told       time.Time
		latest     = map[string]time.Time{}
	)
	if err := a.query(ctx, `
		SELECT u.id, COALESCE(l.plugin_id, ''), COALESCE(l.updated_at, c.last_seen_at)
		FROM unnest($1::text[]) AS u(id)
		LEFT JOIN LATERAL (SELECT s.plugin_id, l.updated_at FROM asset_schedules l JOIN ingestion_schedules s ON s.id = l.schedule_id WHERE l.asset_id = u.id ORDER BY l.updated_at DESC, s.id LIMIT 1) l ON true
		LEFT JOIN LATERAL (SELECT max(c.last_seen_at) AS last_seen_at FROM asset_contributions c WHERE c.asset_id = u.id) c ON true
		WHERE COALESCE(l.updated_at, c.last_seen_at) IS NOT NULL`, []any{ids}, []any{&id, &source, &at}, func() {
		if source == "" {
			if at.After(told) {
				told = at
			}
			return
		}
		a.lastRead[id] = lastRead{source, at}
		if at.After(latest[source]) {
			latest[source] = at
		}
	}); err != nil {
		return err
	}
	for source, at := range latest {
		a.Known = append(a.Known, Known{How: "read", Source: shownWord(source), Day: at.UTC().Format(day)})
	}
	slices.SortFunc(a.Known, func(x, y Known) int { return strings.Compare(x.Source, y.Source) })
	sent, err := a.sent(ctx)
	if err != nil {
		return err
	}
	if sent.After(told) {
		told = sent
	}
	if !told.IsZero() {
		a.Known = append(a.Known, Known{How: "told", Day: told.UTC().Format(day)})
	}
	return nil
}

// sent is when the last of the links that an answer counts was made that no pipeline of this server declares. A name is all that a link keeps of who declared it, so one sent under a pipeline's name still passes for read.
func (a *answering) sent(ctx context.Context) (time.Time, error) {
	pipelines := slices.Collect(maps.Keys(a.by))
	var name string
	ours := map[string]bool{}
	if err := a.query(ctx, `SELECT name FROM ingestion_schedules WHERE name = ANY($1)`, []any{pipelines}, []any{&name}, func() { ours[name] = true }); err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for by, at := range a.by {
		if !ours[by] && at.After(last) {
			last = at
		}
	}
	return last, nil
}

// stale names the sources that haven't been read for longer than their schedule allows, with the day that the oldest of what the answer rests on was read.
func (a *answering) stale(ctx context.Context, signals *assetsignal.Service) error {
	ids := make([]string, 0, len(a.lastRead))
	for id := range a.lastRead {
		ids = append(ids, id)
	}
	stale, err := signals.Stale(ctx, ids)
	if err != nil {
		return err
	}
	oldest := map[string]time.Time{}
	for id, was := range stale {
		if read := a.lastRead[id]; was && (oldest[read.source].IsZero() || read.at.Before(oldest[read.source])) {
			oldest[read.source] = read.at
		}
	}
	late := make([]NotLooked, 0, len(oldest))
	for source, at := range oldest {
		late = append(late, NotLooked{Code: NotLately, Source: shownWord(source), Day: at.UTC().Format(day)})
	}
	slices.SortFunc(late, func(x, y NotLooked) int { return strings.Compare(x.Source, y.Source) })
	a.NotLooked = append(a.NotLooked, late...)
	return nil
}

// list adds a list with the first of some things, unless there are none.
func (a *answering) list(code string, nodes []node, more bool) {
	if len(nodes) == 0 {
		return
	}
	a.Lists = append(a.Lists, List{Code: code, Total: Count{len(nodes), more}, Things: things(nodes[:min(len(nodes), a.shown)])})
}

func things(nodes []node) []Thing {
	out := make([]Thing, len(nodes))
	for i, n := range nodes {
		out[i] = thing(n)
	}
	return out
}

func thing(n node) Thing {
	t := Thing{ID: n.id, Name: shownName(n.name), Type: shownWord(n.kind)}
	if len(n.providers) > 0 {
		t.Source = shownWord(n.providers[0])
	}
	return t
}

func shownName(s string) string { return safetext.Truncate(safetext.Line(s), maxNameShown) }

func shownWord(s string) string { return safetext.Truncate(safetext.Line(s), maxWordShown) }
