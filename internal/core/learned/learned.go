// Package learned says what Marmot worked out by itself from the sources it reads, in numbers and with the newest of it, and what it is doing at this moment. Home, the chat and MCP all take it from here. Whoever asks is told only of what they may view, with both ends of anything that joins two.
package learned

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/suggest"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/safetext"
)

const (
	// maxNewest and maxToConfirm are how many are named, and maxSpans how many of the newest may be spans, which are read anew every day.
	maxNewest    = 8
	maxToConfirm = 5
	maxSpans     = 3
	// maxNow is how much of what goes on at once is told.
	maxNow = 10
	// maxName is how much of a name is shown.
	maxName = 80
)

// What may be worked out, and how sure it is.
const (
	WhatJoin     = "join"
	WhatLink     = "link"
	WhatReplaces = "replaces"
	WhatSpan     = "span"
	WhatRepeats  = "repeats"

	StandingFact   = "fact"
	StandingLikely = "likely"
)

// What Marmot may be doing.
const (
	Reading  = "reading"
	Writing  = "writing"
	Counting = "counting"
	Joining  = "joining"
	Linking  = "linking"
	Placing  = "placing"
)

// Learned is what Marmot worked out by itself.
type Learned struct {
	// Working is set while Now has anything.
	Working bool `json:"working"`
	// Now is what runs at this moment and nothing that waits.
	Now []Doing `json:"now"`
	// Things is how many assets are in the catalog.
	Things int `json:"things"`
	// Links is how many links there are between those, declared by a source, read from a definition or found by an address that one names and one other answers to. Contained is how many of them only say what is inside what.
	Links     int `json:"links"`
	Contained int `json:"contained"`
	// BetweenSystems is how many of the links Marmot found by such an address, a name or another exact identifier.
	BetweenSystems int   `json:"between_systems"`
	Joins          Joins `json:"joins"`
	// Counted is how many tables Marmot counted what they hold of in the last 60 days.
	Counted int `json:"counted"`
	// Replaces is how many tables a person said are replaced by another.
	Replaces int `json:"replaces"`
	// LastLearnedAt is when the last of all this was read, counted or found. It is absent until there is any.
	LastLearnedAt *time.Time `json:"last_learned_at,omitempty"`
	Newest        []Item     `json:"newest"`
	// ToConfirm are guesses that a person can say are right. They are told only to somebody signed in themselves.
	ToConfirm []Item `json:"to_confirm"`
	// WouldHelp is a source that the things in the catalog point at and nobody connected. It is told only to somebody signed in themselves who may connect one and view every asset, and is absent for everybody else.
	WouldHelp *suggest.WouldHelp `json:"would_help,omitempty"`
} // @name Learned

// Joins counts those that no source declares.
type Joins struct {
	// Proved is how many were found by comparing the values of two tables, or by that and by SQL that people wrote.
	Proved int `json:"proved"`
	// Confirmed is how many more a person said are right, which a count alone leaves open.
	Confirmed int `json:"confirmed,omitempty"`
} // @name LearnedJoins

// Doing is one thing Marmot does at this moment.
type Doing struct {
	Doing string `json:"doing" enums:"reading,writing,counting,joining,linking,placing"`
	// Of is the pipeline or the table it is about. Linking and placing are about the whole catalog and have none.
	Of  string `json:"of,omitempty"`
	ID  string `json:"id,omitempty"`
	MRN string `json:"mrn,omitempty"`
	// With is the table whose values the first one's are compared with.
	With    string `json:"with,omitempty"`
	WithID  string `json:"with_id,omitempty"`
	WithMRN string `json:"with_mrn,omitempty"`
} // @name LearnedNow

// Item is one thing Marmot worked out.
type Item struct {
	What    string `json:"what" enums:"join,link,replaces,span,repeats"`
	Of      string `json:"of"`
	ID      string `json:"id"`
	MRN     string `json:"mrn"`
	With    string `json:"with,omitempty"`
	WithID  string `json:"with_id,omitempty"`
	WithMRN string `json:"with_mrn,omitempty"`
	// Standing is likely for what nothing but a guess says.
	Standing string    `json:"standing" enums:"fact,likely"`
	At       time.Time `json:"at"`
	// Columns are those of a join, a span or rows that repeat, and ToColumns those they are joined to, pair by pair.
	Columns   []string `json:"columns,omitempty"`
	ToColumns []string `json:"to_columns,omitempty"`
	// Values is how many different values the columns of a join held and ValuesFound how many of them the other table has. Both are absent where a column is about one person.
	Values      *int64 `json:"values,omitempty"`
	ValuesFound *int64 `json:"values_found,omitempty"`
	// Said is a span in a few words.
	Said string `json:"said,omitempty"`
	// Line is what PUT /assets/table-facts/{id}/{line}/right takes, and MayConfirm whether whoever asks may do that.
	Line string `json:"line,omitempty"`
	// Doubt is what leaves a join open: its values only count up, or are few.
	Doubt string `json:"doubt,omitempty" enums:"counts_up,few"`
	// Confirmed is who said that a join is right, where that is what it rests on.
	Confirmed  *tablefacts.Confirmed `json:"confirmed,omitempty"`
	MayConfirm *bool                 `json:"may_confirm,omitempty"`
} // @name LearnedItem

// Facts is what was measured of tables.
type Facts interface {
	AllJoins(ctx context.Context, sees tablefacts.Sees) ([]tablefacts.LearnedJoin, error)
	CountedTables(ctx context.Context) ([]tablefacts.CountedTable, error)
	Spans(ctx context.Context, assetIDs []string) (map[string]tablefacts.Span, error)
	Guesses(ctx context.Context, sees tablefacts.Sees, most int) ([]tablefacts.LearnedGuess, error)
	AllReplaced(ctx context.Context, sees tablefacts.Sees) ([]tablefacts.ReplacedTable, error)
}

// Links are those between systems.
type Links interface {
	All(ctx context.Context, viewer auth.Principal, newest int) (int, []assetlinks.Pair, error)
}

// Counter tells what this server counts at this moment.
type Counter interface{ Doing() *tablefacts.Doing }

// Wanted tells what would help Marmot to learn more.
type Wanted interface {
	WouldHelp(ctx context.Context) (*suggest.WouldHelp, error)
}

// Service works it out.
type Service struct {
	db      *pgxpool.Pool
	sight   sight.Sight
	roles   sight.Roles
	facts   Facts
	links   Links
	counter Counter
	wanted  Wanted
	kept    kept
	now     latest
}

// New has the counter be nil where nothing is counted.
func New(db *pgxpool.Pool, s sight.Sight, roles sight.Roles, facts Facts, links Links, counter Counter) *Service {
	return &Service{db: db, sight: s, roles: roles, facts: facts, links: links, counter: counter}
}

// WithWanted adds the source that would help.
func (s *Service) WithWanted(w Wanted) *Service {
	s.wanted = w
	return s
}

// Of is what viewer may be told. What was worked out is kept for a moment, for longer the longer it took. person is set for somebody signed in themselves, who is told guesses as well: nothing with those may reach a model.
func (s *Service) Of(ctx context.Context, viewer auth.Principal, person bool) (*Learned, error) {
	all, err := s.sight.SeesEverything(ctx, viewer)
	if err != nil {
		return nil, fmt.Errorf("asking what may be seen: %w", err)
	}
	visitor := sight.IsVisitor(viewer)
	person = person && !visitor
	key := ""
	switch {
	case !all && viewer == nil:
		key = "nobody"
	case !all:
		key = string(viewer.Type()) + ":" + viewer.ID()
	case visitor:
		key = "visitors"
	}
	if person {
		key += "+"
	}
	work := func(ctx context.Context) (*Learned, error) { return s.workOut(ctx, viewer, all, person) }
	var known *Learned
	if !all && viewer != nil && auth.IsNarrowed(viewer) {
		// In a channel the same person sees less, by who else is in it
		known, err = work(ctx)
	} else {
		known, err = s.kept.get(ctx, key, work)
	}
	if err != nil {
		return nil, err
	}
	out := *known
	if out.Now, err = s.doing(ctx, viewer); err != nil {
		return nil, err
	}
	out.Working = len(out.Now) > 0
	if s.wanted != nil && person && all && viewer.HasPermission("ingestion", "manage") && viewer.HasPermission("assets", "view") {
		if out.WouldHelp, err = s.wanted.WouldHelp(ctx); err != nil {
			return nil, err
		}
	}
	may := !visitor && viewer != nil && viewer.HasPermission("assets", "manage")
	out.ToConfirm = slices.Clone(out.ToConfirm)
	for i := range out.ToConfirm {
		out.ToConfirm[i].MayConfirm = &may
	}
	return &out, nil
}

func (s *Service) workOut(ctx context.Context, viewer auth.Principal, all, person bool) (*Learned, error) {
	out := &Learned{Now: []Doing{}, Newest: []Item{}, ToConfirm: []Item{}}
	var last time.Time
	learned := func(at time.Time) {
		if at.After(last) {
			last = at
		}
	}
	if err := s.catalog(ctx, viewer, all, out, learned); err != nil {
		return nil, err
	}
	between, linked, err := s.links.All(ctx, viewer, maxNewest)
	if err != nil {
		return nil, err
	}
	out.BetweenSystems = between
	out.Links += between
	for _, p := range linked {
		learned(p.Since)
		out.Newest = append(out.Newest, Item{What: WhatLink, ID: p.Pointing, WithID: p.Answering, Standing: StandingFact, At: p.Since})
	}
	// What comes from the rows of tables, and what a person said of one, is not for people without an account
	if !sight.IsVisitor(viewer) {
		if err := s.measured(ctx, viewer, person, out, learned); err != nil {
			return nil, err
		}
	}
	if !last.IsZero() {
		out.LastLearnedAt = &last
	}
	slices.SortStableFunc(out.Newest, func(a, b Item) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID)) })
	out.Newest = out.Newest[:min(len(out.Newest), maxNewest)]
	return out, s.name(ctx, out)
}

// measured adds what was found by reading tables.
func (s *Service) measured(ctx context.Context, viewer auth.Principal, person bool, out *Learned, learned func(time.Time)) error {
	sees := tablefacts.Sees(sight.ByMRN(s.db, s.sight, viewer))
	joins, err := s.facts.AllJoins(ctx, sees)
	if err != nil {
		return err
	}
	// What a person said and what was found since speaks against is on the table's page, with both
	joins = slices.DeleteFunc(slices.Clone(joins), func(j tablefacts.LearnedJoin) bool { return j.Against })
	// One that a count or SQL shows is that, whoever else said so
	bySomebody := func(j tablefacts.LearnedJoin) bool { return j.Confirmed != nil && !j.Proved }
	learnedAt := func(j tablefacts.LearnedJoin) time.Time {
		if bySomebody(j) {
			return j.Confirmed.At
		}
		return j.CheckedAt
	}
	slices.SortStableFunc(joins, func(a, b tablefacts.LearnedJoin) int { return learnedAt(b).Compare(learnedAt(a)) })
	for i, j := range joins {
		if bySomebody(j) {
			out.Joins.Confirmed++
		} else {
			out.Joins.Proved++
		}
		if i >= maxNewest {
			continue
		}
		learned(learnedAt(j))
		item := joinItem(j.From.ID, j.KnownJoin, j.Personal)
		if item.At = learnedAt(j); bySomebody(j) {
			item.Confirmed = j.Confirmed
		}
		out.Newest = append(out.Newest, item)
	}
	counted, err := s.facts.CountedTables(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, len(counted))
	for i, t := range counted {
		ids[i] = t.ID
	}
	seen, err := s.sight.Sees(ctx, viewer, ids)
	if err != nil {
		return fmt.Errorf("asking which tables may be seen: %w", err)
	}
	counted = slices.DeleteFunc(counted, func(t tablefacts.CountedTable) bool { return !seen[t.ID] })
	out.Counted = len(counted)
	ids = ids[:0]
	for _, t := range counted[:min(len(counted), 2*maxNewest)] {
		learned(t.At)
		ids = append(ids, t.ID)
	}
	spans, err := s.facts.Spans(ctx, ids)
	if err != nil {
		return err
	}
	told := 0
	for _, id := range ids {
		if span, ok := spans[id]; ok && told < maxSpans {
			told++
			out.Newest = append(out.Newest, Item{What: WhatSpan, ID: id, Standing: StandingFact, At: span.CheckedAt, Columns: []string{span.Column}, Said: span.Said()})
		}
	}
	replaced, err := s.facts.AllReplaced(ctx, sees)
	if err != nil {
		return err
	}
	ids = ids[:0]
	for _, r := range replaced {
		ids = append(ids, r.ID)
	}
	if seen, err = s.sight.Sees(ctx, viewer, ids); err != nil {
		return fmt.Errorf("asking which tables may be seen: %w", err)
	}
	for _, r := range replaced {
		if !seen[r.ID] {
			continue
		}
		learned(r.SaidAt)
		standing := StandingLikely
		if r.Confirmed {
			standing = StandingFact
		}
		if out.Replaces++; out.Replaces <= maxNewest {
			out.Newest = append(out.Newest, Item{What: WhatReplaces, ID: r.Replaced.ID, WithID: r.ID, Standing: standing, At: r.SaidAt})
		}
	}
	if !person {
		return nil
	}
	guesses, err := s.facts.Guesses(ctx, sees, maxToConfirm)
	if err != nil {
		return err
	}
	for _, g := range guesses {
		if g.Join != nil {
			item := joinItem(g.Table.ID, *g.Join, g.Join.Values == 0)
			item.Standing, item.Line, item.Doubt = StandingLikely, g.Line, g.Join.Doubt
			out.ToConfirm = append(out.ToConfirm, item)
			continue
		}
		out.ToConfirm = append(out.ToConfirm, Item{What: WhatRepeats, ID: g.Table.ID, Standing: StandingLikely, At: g.At, Columns: []string{g.Column}, Line: g.Line})
	}
	return nil
}

// joinItem is a join as a fact, without how many values were found where a column is about one person.
func joinItem(from string, j tablefacts.KnownJoin, personal bool) Item {
	item := Item{What: WhatJoin, ID: from, WithID: j.To.ID, Standing: StandingFact, At: j.CheckedAt, Columns: j.Columns, ToColumns: j.ToColumns}
	if !personal {
		item.Values, item.ValuesFound = &j.Values, &j.ValuesFound
	}
	return item
}

// Of what is in the catalog, what Marmot wrote about itself and what no source listed are left out, as on the map on Home. An edge that was only observed is a record of what an agent or a query read.
const (
	things = `FROM assets a WHERE NOT a.is_stub AND split_part(split_part(a.mrn, '/', 5), '@', 1) <> 'marmot'`
	edges  = `FROM lineage_edges e WHERE e.origin <> 'observed'`
	inside = `COALESCE(e.type = 'CONTAINS', FALSE)`
)

// atOnce is how many things are asked about in one go.
const atOnce = 5000

// catalog counts what sources listed and how that is linked.
func (s *Service) catalog(ctx context.Context, viewer auth.Principal, all bool, out *Learned, learned func(time.Time)) error {
	if all {
		var at *time.Time
		if err := s.db.QueryRow(ctx, `SELECT count(*) `+things).Scan(&out.Things); err != nil {
			return fmt.Errorf("counting things: %w", err)
		}
		if err := s.db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE `+inside+`), max(e.created_at) `+edges).Scan(&out.Links, &out.Contained, &at); err != nil {
			return fmt.Errorf("counting links: %w", err)
		}
		if at != nil {
			learned(*at)
		}
		return nil
	}
	if err := s.each(ctx, viewer, `SELECT a.id, a.id, FALSE, a.created_at `+things, func(bool, time.Time) { out.Things++ }); err != nil {
		return fmt.Errorf("counting things: %w", err)
	}
	if err := s.each(ctx, viewer, `SELECT x.id, y.id, `+inside+`, e.created_at FROM lineage_edges e JOIN assets x ON x.mrn = e.source_mrn JOIN assets y ON y.mrn = e.target_mrn WHERE e.origin <> 'observed'`, func(within bool, at time.Time) {
		learned(at)
		if out.Links++; within {
			out.Contained++
		}
	}); err != nil {
		return fmt.Errorf("counting links: %w", err)
	}
	return nil
}

// each tells of the rows whose two things viewer may both see.
func (s *Service) each(ctx context.Context, viewer auth.Principal, sql string, tell func(within bool, at time.Time)) error {
	type pair struct {
		a, b   string
		within bool
		at     time.Time
	}
	rows, err := s.db.Query(ctx, sql)
	if err != nil {
		return err
	}
	defer rows.Close()
	var some []pair
	take := func() error {
		ids := make([]string, 0, 2*len(some))
		for _, p := range some {
			ids = append(ids, p.a, p.b)
		}
		seen, err := s.sight.Sees(ctx, viewer, ids)
		if err != nil {
			return err
		}
		for _, p := range some {
			if seen[p.a] && seen[p.b] {
				tell(p.within, p.at)
			}
		}
		some = some[:0]
		return nil
	}
	var p pair
	if _, err := pgx.ForEachRow(rows, []any{&p.a, &p.b, &p.within, &p.at}, func() error {
		if some = append(some, p); len(some) < atOnce {
			return nil
		}
		return take()
	}); err != nil {
		return err
	}
	return take()
}

type named struct{ name, mrn string }

func (s *Service) names(ctx context.Context, ids []string) (map[string]named, error) {
	out := map[string]named{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id, COALESCE(NULLIF(name, ''), mrn), mrn FROM assets WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the names of things: %w", err)
	}
	var id string
	var n named
	if _, err := pgx.ForEachRow(rows, []any{&id, &n.name, &n.mrn}, func() error {
		out[id] = named{safetext.Truncate(safetext.Line(n.name), maxName), n.mrn}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading the names of things: %w", err)
	}
	return out, nil
}

// name fills in what the things are called. One that went meanwhile is left out.
func (s *Service) name(ctx context.Context, out *Learned) error {
	var ids []string
	for _, i := range slices.Concat(out.Newest, out.ToConfirm) {
		ids = append(ids, i.ID, i.WithID)
	}
	names, err := s.names(ctx, ids)
	if err != nil {
		return err
	}
	fill := func(list []Item) []Item {
		kept := list[:0]
		for _, i := range list {
			of, there := names[i.ID]
			with, both := names[i.WithID]
			if !there || i.WithID != "" && !both {
				continue
			}
			i.Of, i.MRN, i.With, i.WithMRN = of.name, of.mrn, with.name, with.mrn
			kept = append(kept, i)
		}
		return kept
	}
	out.Newest, out.ToConfirm = fill(out.Newest), fill(out.ToConfirm)
	return nil
}
