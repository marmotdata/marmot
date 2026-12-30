package tasks

import (
	"context"
	"errors"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// What someone may do, asked before they do it, so a page offers only what will work. It is only advice: each method decides again, by the same checks.

// Rights is what someone may do to a task as it is now: nil where they may, and otherwise the error the method would return.
type Rights struct {
	// Change covers saving, renaming, pausing and deleting it, stopping its runs, discarding its held events and pausing or resuming its actions.
	Change error
	// Run covers a run now and a run on its held events. The instance's caps on runs are not looked at.
	Run error
	// Resume is about whether it may be on, whether or not it is on already.
	Resume error
	// Read is about what its runs found and did. An earlier run that acted as someone else has its own answer, see RunRights.
	Read error
}

// Rights says what actor may do to each of list, tasks as Get or List returned them.
func (s *Service) Rights(ctx context.Context, actor Actor, list ...*Task) ([]Rights, error) {
	models := map[[3]string]error{}
	starts := map[RunAs]error{}
	out := make([]Rights, 0, len(list))
	for _, t := range list {
		var r Rights
		if actor.Principal == nil || !s.access.MayRead(ctx, actor.Principal, t) {
			r.Read = ErrNotReader
		}
		if !s.access.MayChange(ctx, actor.Principal, t) {
			r.Change, r.Run, r.Resume = ErrNotOwner, ErrNotOwner, ErrNotOwner
			out = append(out, r)
			continue
		}
		start, asked := starts[t.RunAs]
		if !asked {
			start = s.mayStart(ctx, actor, t)
			if start != nil && !errors.Is(start, ErrNotRunAs) {
				return nil, start
			}
			starts[t.RunAs] = start
		}
		names := [3]string{t.ModelConnectionID, t.PlanningModelConnectionID, t.FallbackModelConnectionID}
		model, asked := models[names]
		if !asked {
			_, model = s.resolveModels(ctx, t)
			models[names] = model
		}
		why := func(resume bool) error {
			switch {
			case start != nil:
				return start
			case modelStops(model, resume):
				return model
			case len(t.NeedsSwitchingOn) > 0:
				return t.needsSwitchingOn()
			case !resume && !t.Enabled:
				return t.paused()
			}
			return nil
		}
		r.Run, r.Resume = why(false), why(true)
		if r.Run == nil && t.HeldEvents == 0 {
			if _, err := s.lastEvent(ctx, t); errors.Is(err, ErrNoEventYet) {
				r.Run = err
			} else if err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// RunRights is what someone may do to a run: nil where they may, and otherwise why not.
type RunRights struct {
	Cancel error
	// Read is about its result, its steps and the events that started it.
	Read error
}

// RunRights says what actor may do to each of runs.
func (s *Service) RunRights(ctx context.Context, actor Actor, runs ...*Run) ([]RunRights, error) {
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.TaskID)
	}
	tasks, err := s.store.tasksByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]RunRights, 0, len(runs))
	for _, r := range runs {
		t := tasks[r.TaskID]
		if t == nil {
			// Deleted since the run was read, and its runs with it
			out = append(out, RunRights{Cancel: ErrRunNotFound, Read: ErrRunNotFound})
			continue
		}
		var rr RunRights
		if !s.mayReadRun(ctx, actor.Principal, t, r) {
			rr.Read = ErrNotReader
		}
		switch {
		case !s.access.MayChange(ctx, actor.Principal, t):
			rr.Cancel = ErrNotOwner
		case r.Status != StatusPending && r.Status != StatusRunning:
			rr.Cancel = ErrRunFinished
		}
		out = append(out, rr)
	}
	return out, nil
}

// Takeover is what saving someone else's task changes besides what is saved.
type Takeover struct {
	// Owner is who owns it afterwards: whoever saves it. Until then it is the task's own owner, who can no longer change it once it is saved.
	Owner TaskOwner `json:"owner"`
	// RunAs is who it runs as afterwards, unless the save names a service account.
	RunAs RunAs `json:"run_as"`
} // @name TaskTakeover

// Takeover says what saving t would change for its owner, when actor may save it and it is not theirs. It is nil for one's own task.
func (s *Service) Takeover(ctx context.Context, actor Actor, t *Task) (*Takeover, error) {
	owner := actor.owner()
	if owner == nil || t.Owner.is(owner.Type, owner.ID) || !s.access.MayChange(ctx, actor.Principal, t) {
		return nil, nil
	}
	runAs, err := s.runAs(ctx, actor, "")
	if errors.Is(err, ErrRunAsNotAllowed) || errors.Is(err, ErrServiceAccountForbidden) || errors.As(err, new(*ValidationError)) {
		// They could not save it, so it cannot become theirs
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	owner.Name = actor.Principal.DisplayName()
	return &Takeover{Owner: *owner, RunAs: runAs}, nil
}

// MayCreate returns nil when actor is someone a new task could belong to and run as.
func (s *Service) MayCreate(ctx context.Context, actor Actor) error {
	_, err := s.runAs(ctx, actor, "")
	return err
}

// MayDraft returns nil when there is a model to draft with, and ErrDraftUnavailable or ErrDraftNoDefault when there is none. A model that is there and cannot be used now is found out by drafting.
func (s *Service) MayDraft(ctx context.Context) error {
	if _, err := s.draftModel(ctx); errors.Is(err, ErrDraftUnavailable) {
		return err
	}
	return nil
}

// Readable returns the task with this id and whether viewer may read what its runs found and did.
func (s *Service) Readable(ctx context.Context, viewer auth.Principal, id string) (*Task, bool, error) {
	t, err := s.store.getTask(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return t, viewer != nil && s.access.MayRead(ctx, viewer, t), nil
}
