package tasks

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// maxNotApproved is how many of its changes that were not approved a run is told of, the newest.
const maxNotApproved = 10

// notApproved are the changes t asked for that people declined or left to expire since its last good run began, or in the time a decline holds when that is longer, as a run remembers nothing. Of changes that are the same only the newest counts. One that expired is told once, since it may be asked for again.
//
// What a person wrote when they declined counts as a person's words and not as text from outside: only someone who may approve the change, or who the agent runs as, can write it. Whether a change needs approval is decided in code, from what the run read. The change itself was a run's to word, which may have read anything, so of it only names and numbers are passed on, as of an event. Where they came of what that run read, any change this agent asks of the same tool and target waits for a person as long as a decline holds: see actions.heldBack. What came of text from outside, or of a read longer ago than that, is not passed on at all.
func (s *Service) notApproved(ctx context.Context, as auth.Principal, t *Task) (told []agent.NotApproved, more int, err error) {
	now := s.now()
	since := now.Add(-actions.DeclinedFor)
	last, err := s.store.lastSucceeded(ctx, t.ID)
	if err != nil {
		return nil, 0, err
	}
	if !last.IsZero() && last.Before(since) {
		since = last
	}
	list, _, err := s.actions.List(ctx, as, actions.Filter{TaskID: t.ID, Limit: 100})
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]bool{}
	for _, p := range list {
		if p.UndoOf != "" || p.RunAs.Type != t.RunAs.Type || p.RunAs.ID != t.RunAs.ID {
			continue
		}
		key, err := json.Marshal([]any{p.PipelineID, p.Source, p.Action, p.Target, p.Params})
		if err != nil {
			return nil, 0, err
		}
		if seen[string(key)] {
			continue
		}
		seen[string(key)] = true
		c := s.notApprovedOf(ctx, p, now)
		switch {
		case c == nil || c.At.Before(since), c.By == "" && c.At.Before(last):
		case len(told) == maxNotApproved:
			more++
		default:
			told = append(told, *c)
		}
	}
	return told, more, nil
}

// notApprovedOf is p as a later run is told of it, or nil when it was neither declined nor left to expire.
func (s *Service) notApprovedOf(ctx context.Context, p *actions.Proposal, now time.Time) *agent.NotApproved {
	c := &agent.NotApproved{Action: p.Action, Source: p.Source, At: p.ExpiresAt}
	switch p.Status {
	case actions.StatusRejected:
		if p.DecidedAt != nil {
			c.At = *p.DecidedAt
		}
		c.By, c.Why = actions.WhoDeclined(p)
	case actions.StatusExpired:
	case actions.StatusPending, actions.StatusApproving:
		if p.ExpiresAt.After(now) {
			return nil
		}
	default:
		return nil
	}
	cameOfRead := p.ApprovalReasonRead || actions.MovedOn(p)
	if p.ApprovalReason != "" && (!cameOfRead || c.At.Before(now.Add(-actions.DeclinedFor))) {
		c.LeftOut = true
		return c
	}
	if saysNoMore(p.Target, maxToldLink) && !sensitivity.HoldsAddress(p.Target) {
		c.Target = p.Target
	}
	c.Params = map[string]any{}
	for name, v := range p.Params {
		if n, ok := v.(json.Number); ok {
			v = strings.TrimSpace(n.String())
		}
		// A name such as email says what the value is, and then no model is told it that may not be
		if !plainFact(v) || sensitivity.HoldsAddress(v) || s.sensitive.Classify(ctx, agent.Recorded(map[string]any{name: v})).Class != sensitivity.Clean {
			c.LeftOut = true
			continue
		}
		c.Params[name] = v
	}
	return c
}
