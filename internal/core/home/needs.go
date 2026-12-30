// Package home reads what Home shows a person.
package home

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/runs"
)

// maxRows is how many of the things that wait are named. The rest is a number that leads to the page that lists them.
const maxRows = 3

// patience is how long one kind may take, so that a slow one is said to be unread rather than holding up the page.
const patience = 5 * time.Second

// Kind is what waits for a person.
type Kind string

const (
	KindChange   Kind = "change"
	KindPipeline Kind = "pipeline"
	KindReview   Kind = "review"
	// KindJob is of a job of the catalog that failed, which waits for nobody in particular. Only Unread names it.
	KindJob Kind = "job"
)

// Why something waits for this person rather than for somebody else.
const (
	WhyYou    = "you"
	WhyTeam   = "team"
	WhySetUp  = "set_up"
	WhyMay    = "may"
	WhyNobody = "nobody"
)

var ranks = map[string]int{WhyYou: 0, WhySetUp: 0, WhyTeam: 1, WhyMay: 2, WhyNobody: 2}

// Row is one thing that waits.
type Row struct {
	Kind Kind   `json:"kind" swaggertype:"string" enums:"change,pipeline,review"`
	ID   string `json:"id"`
	// Title is the change's summary, or the name of the pipeline or knowledge entry.
	Title string `json:"title"`
	// Tool and Source say what a change is where its summary is too long to be a title, and Undo that it takes back another.
	Tool   string `json:"tool,omitempty"`
	Source string `json:"source,omitempty"`
	Undo   bool   `json:"undo,omitempty"`
	// Why is you when it names the person or is theirs, team when it is one of their teams', set_up for a pipeline they made that has no owner, may for a change that anyone who may approve can decide, and nobody for a pipeline without an owner.
	Why string `json:"why" enums:"you,team,set_up,may,nobody"`
} // @name HomeNeed

// Count is how many of a kind wait.
type Count struct {
	Kind  Kind `json:"kind" swaggertype:"string" enums:"change,pipeline,review"`
	Total int  `json:"total"`
} // @name HomeNeedCount

// Needs is what waits for a person.
type Needs struct {
	Rows []Row `json:"rows"`
	// Looked holds each kind that was read, with how many wait. A kind the person may not see is in neither this nor Unread.
	Looked []Count `json:"looked"`
	// Unread are the kinds that could not be read, so nobody can say that nothing waits.
	Unread []Kind `json:"unread" swaggertype:"array,string"`
	// Failed is set when the newest run of a job of the catalog failed in the last day. It is told to whoever may view that job, and is nothing that waits for them.
	Failed *Failed `json:"failed,omitempty"`
} // @name HomeNeeds

type Changes interface {
	List(ctx context.Context, by auth.Principal, f actions.Filter) ([]*actions.Proposal, int, error)
}

type Pipelines interface {
	SearchSchedules(ctx context.Context, f runs.ScheduleFilter) ([]*runs.Schedule, int, error)
}

type Entries interface {
	List(ctx context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error)
}

type Jobs interface {
	Failed(ctx context.Context, by auth.Principal) (*Failed, error)
}

type Service struct {
	changes   Changes
	pipelines Pipelines
	entries   Entries
	jobs      Jobs
}

func NewService(changes Changes, pipelines Pipelines, entries Entries, jobs Jobs) *Service {
	return &Service{changes: changes, pipelines: pipelines, entries: entries, jobs: jobs}
}

// Needs returns what waits for by, what is theirs first. Nothing waits for a machine, a channel or a visitor, whatever they may do.
func (s *Service) Needs(ctx context.Context, by auth.Principal) *Needs {
	out := &Needs{Rows: []Row{}, Looked: []Count{}, Unread: []Kind{}}
	if by == nil || by.Type() != auth.PrincipalTypeUser || auth.IsNarrowed(by) {
		return out
	}
	for _, k := range []struct {
		kind Kind
		may  bool
		read func(context.Context, auth.Principal) ([]Row, int, error)
	}{
		{KindChange, by.HasPermission("tool", "use"), s.waitingChanges},
		{KindPipeline, by.HasPermission("ingestion", "view") || by.HasPermission("ingestion", "manage"), s.failedPipelines},
		{KindReview, by.HasPermission("assets", "view") && by.HasPermission("assets", "manage"), s.dueReviews},
	} {
		if !k.may {
			continue
		}
		within, cancel := context.WithTimeout(ctx, patience)
		rows, total, err := k.read(within, by)
		cancel()
		if err != nil {
			log.Error().Err(err).Str("kind", string(k.kind)).Msg("Failed to read what waits for a person")
			out.Unread = append(out.Unread, k.kind)
			continue
		}
		out.Rows = append(out.Rows, rows...)
		out.Looked = append(out.Looked, Count{k.kind, total})
	}
	slices.SortStableFunc(out.Rows, func(a, b Row) int { return cmp.Compare(ranks[a.Why], ranks[b.Why]) })
	out.Rows = out.Rows[:min(len(out.Rows), maxRows)]
	if by.HasPermission("assets", "view") {
		within, cancel := context.WithTimeout(ctx, patience)
		defer cancel()
		var err error
		if out.Failed, err = s.jobs.Failed(within, by); err != nil {
			log.Error().Err(err).Msg("Failed to read which jobs failed")
			out.Unread = append(out.Unread, KindJob)
		}
	}
	return out
}

func (s *Service) waitingChanges(ctx context.Context, by auth.Principal) ([]Row, int, error) {
	list, total, err := s.changes.List(ctx, by, actions.Filter{Ready: true, Limit: maxRows})
	rows := make([]Row, 0, len(list))
	for _, p := range list {
		why := WhyTeam
		if len(p.Approvers) == 0 {
			why = WhyMay
		} else if slices.ContainsFunc(p.Approvers, func(a actions.ApproverRef) bool { return a.Type == actions.ApproverUser && a.ID == by.ID() }) {
			why = WhyYou
		}
		rows = append(rows, Row{Kind: KindChange, ID: p.ID, Title: p.Summary, Tool: cmp.Or(p.ToolTitle, p.Action), Source: p.Source, Undo: p.UndoOf != "", Why: why})
	}
	return rows, total, err
}

func (s *Service) failedPipelines(ctx context.Context, by auth.Principal) ([]Row, int, error) {
	enabled := true
	list, total, err := s.pipelines.SearchSchedules(ctx, runs.ScheduleFilter{
		Enabled: &enabled, Status: runs.JobStatusFailed, Limit: maxRows,
		LooksAfter: &runs.LooksAfter{UserID: by.ID(), Unowned: by.HasPermission("ingestion", "manage")},
	})
	rows := make([]Row, 0, len(list))
	for _, p := range list {
		why := WhyNobody
		switch {
		case p.OwnerType != nil && *p.OwnerType == "team":
			why = WhyTeam
		case p.OwnerType != nil:
			why = WhyYou
		case p.CreatedBy != nil && *p.CreatedBy == by.ID():
			why = WhySetUp
		}
		rows = append(rows, Row{Kind: KindPipeline, ID: p.ID, Title: p.Name, Why: why})
	}
	return rows, total, err
}

func (s *Service) dueReviews(ctx context.Context, by auth.Principal) ([]Row, int, error) {
	list, total, err := s.entries.List(ctx, knowledge.ListFilter{ReviewDue: true, OwnerID: by.ID(), Sort: "review", Limit: maxRows})
	rows := make([]Row, 0, len(list))
	for _, e := range list {
		why := WhyTeam
		if slices.ContainsFunc(e.Owners, func(o knowledge.Owner) bool { return o.Type == "user" && o.ID == by.ID() }) {
			why = WhyYou
		}
		rows = append(rows, Row{Kind: KindReview, ID: e.AssetID, Title: e.Name, Why: why})
	}
	return rows, total, err
}
