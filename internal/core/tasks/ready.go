package tasks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// A run has every tool its agent uses or it does not run: without them it would answer as if it had looked, or say that it asked for a change it had no way to ask for. A runner that is not there may only be starting, so the run is put back at once and tried again, soon at first and then as often and as long as an event that cannot be decided. It waits as any run that has not started does: it holds no place of another, and pausing, taking over or cancelling ends it. What nobody can wait out ends it at once.

const (
	// toolsRetryFirst is how long a run that was put back waits in its first toolsRetrySoon, in which most runners start. After that it waits eventRetryEvery.
	toolsRetryFirst = 5 * time.Second
	toolsRetrySoon  = time.Minute
)

// missingTool is why a run cannot have a tool its agent uses. passing is set when that may go away by itself.
type missingTool struct {
	why     string
	passing bool
}

// missingTool is what t cannot use now, first what nobody can wait out, or nil, in the words by may hear. Nothing is missing for a task whose tools are paused, which runs without them as before.
func (s *Service) missingTool(ctx context.Context, t *Task, by auth.Principal) (*missingTool, error) {
	if s.actions == nil || len(t.Actions) == 0 {
		return nil, nil
	}
	if err := s.actionsAllowed(ctx, t); isDecision(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var passing *missingTool
	for _, b := range t.Actions {
		sa, err := s.lookupRunning(ctx, b.Source, b.Action)
		tool := cmp.Or(b.Title, b.Action)
		var nobody *notServedError
		switch {
		case errors.Is(err, errReportUnknown):
			return nil, err
		case errors.As(err, &nobody) && nobody.why.Cause == pipelinetools.CauseNoneServed:
			return &missingTool{why: fmt.Sprintf("This agent cannot use %s. %s", tool, nobody.why.For(by))}, nil
		case errors.As(err, &nobody):
			pipelines, err := s.store.switches(ctx, []string{b.Source}, nil)
			if err != nil {
				return nil, err
			}
			on := slices.ContainsFunc(pipelines, func(p *pipelineSwitches) bool { return p.has(SwitchTool, b.Action) })
			if !on && !by.HasPermission("ingestion", "view") {
				// Gone and switched off read the same to them, as in chat
				return &missingTool{why: fmt.Sprintf("This agent cannot use %s. %s", tool, &pipelinetools.Why{Cause: pipelinetools.CauseMissing, Pipeline: b.Source})}, nil
			}
			if len(pipelines) == 0 {
				return &missingTool{why: fmt.Sprintf("This agent uses %s of the pipeline %q, which no longer exists. Take it out of the agent, or add the pipeline again.", tool, b.Source)}, nil
			}
			if !on {
				return &missingTool{why: fmt.Sprintf("This agent uses %s of the pipeline %q, which is switched off. Switch it on, and it can run again.", tool, b.Source)}, nil
			}
			passing = cmp.Or(passing, &missingTool{passing: true, why: fmt.Sprintf("This agent uses %s of the pipeline %q, whose runner is not running yet.", tool, b.Source)})
		case err != nil:
			return &missingTool{why: fmt.Sprintf("This agent cannot use %s of the pipeline %q: %s.", tool, b.Source, err)}, nil
		case int(sa.spec.Risk) != b.Risk:
			return &missingTool{why: fmt.Sprintf("What %s of the pipeline %q can do has changed since this agent was saved. Look at it and save the agent again.", tool, b.Source)}, nil
		}
	}
	return passing, nil
}

// lookupRunning is lookupServed for a runner that is there now: what one that left had served stays known, and nothing can be asked of it.
func (s *Service) lookupRunning(ctx context.Context, source, action string) (*servedAction, error) {
	if s.triggers != nil {
		if _, connected, err := s.triggers.ServedTools(ctx, source); err == nil && !connected {
			return nil, s.notServed(ctx, source)
		}
	}
	return s.lookupServed(ctx, source, action)
}

// withoutTools ends a run that did nothing because a tool is missing, or puts it back to be tried again.
func (s *Service) withoutTools(ctx context.Context, t *Task, r *Run, missing *missingTool, end func(finish)) {
	why := missing.why
	if missing.passing {
		if r.StartedAt == nil || s.now().Sub(*r.StartedAt) < eventRetryLimit {
			back, stopped, err := s.store.putBack(ctx, r.ID, s.replica, t, why+" Marmot tries again shortly.")
			switch {
			case err != nil:
				log.Error().Err(err).Str("run_id", r.ID).Msg("A run that waits for its tools could not be put back")
			case back:
				log.Info().Str("task_id", r.TaskID).Str("run_id", r.ID).Msg("A run waits for the tools its agent uses and is tried again")
				return
			case stopped != "":
				end(finish{status: StatusCancelled, code: agent.CodeCancelled, msg: stopped})
				return
			}
		} else {
			why += fmt.Sprintf(" It was still away %d minutes after the first try.", int(eventRetryLimit.Minutes()))
		}
	}
	end(finish{status: StatusFailed, code: CodeToolsUnavailable, msg: why + " Nothing was done."})
}
