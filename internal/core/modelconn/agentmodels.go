package modelconn

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// AgentModels are the connections an agent's run could call, as they are now.
type AgentModels struct {
	Run Connection
	// Planning is the one that decides on changes, nil when the run's own model does.
	Planning *Connection
	Fallback *Connection
	// ContinueOn is the one the rule for sensitive data goes on with, nil when the others may all have it or none is chosen.
	ContinueOn *Connection
}

// Unpriced are those with no price, each once. An agent with a budget can use none of them.
func (m AgentModels) Unpriced() []Connection {
	out := []Connection{}
	for _, c := range []*Connection{&m.Run, m.Planning, m.Fallback, m.ContinueOn} {
		if c != nil && !c.Prices().Known() && !slices.ContainsFunc(out, func(o Connection) bool { return o.ID == c.ID }) {
			out = append(out, *c)
		}
	}
	return out
}

// ForAgent returns what a run would use whose agent names run, planning and fallback, each of which may be empty as in an Opening. It returns a *SlotError when one that is named is gone, and what Resolve does when none is named and there is no default.
func (s *Service) ForAgent(ctx context.Context, run, planning, fallback string) (AgentModels, error) {
	var out AgentModels
	res, err := s.Resolve(ctx, PurposeTasks, run)
	if run != "" && errors.Is(err, ErrNotFound) {
		return out, &SlotError{Slot: SlotRun, Err: err}
	}
	if err != nil {
		return out, err
	}
	out.Run = res.Connection
	named := func(slot Slot, id string) (*Connection, error) {
		c, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, &SlotError{Slot: slot, Err: err}
		}
		return c, err
	}
	if planning != "" {
		if out.Planning, err = named(SlotPlanning, planning); err != nil {
			return out, err
		}
	} else {
		d, err := s.storedDefaults(ctx)
		if err != nil {
			return out, err
		}
		if id := cmp.Or(s.fixedDefaults().PlanningModelID, d.PlanningModelID); id != "" {
			// The default may be gone, and then the run's own model decides
			if out.Planning, err = s.Get(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
				return out, err
			}
		}
	}
	if out.Planning != nil && out.Planning.ID == out.Run.ID {
		out.Planning = nil
	}
	if fallback != "" {
		if out.Fallback, err = named(SlotFallback, fallback); err != nil {
			return out, err
		}
	}
	rule, err := s.sensitiveData(ctx)
	if err != nil {
		return out, err
	}
	kept := func(c *Connection) bool { return c != nil && !rule.permitsSensitive(c.Location) }
	if rule.ContinueOn != "" && (kept(&out.Run) || kept(out.Planning) || kept(out.Fallback)) {
		if out.ContinueOn, err = s.Get(ctx, rule.ContinueOn); err != nil && !errors.Is(err, ErrNotFound) {
			return out, err
		}
	}
	return out, nil
}

// MayHave reports whether the connection id may be sent a context that holds h, by the rule and by where the connection runs now. What cannot be read counts as no. It decides nothing about what is sent, which a Session does, and serves to leave out what would only be refused.
func (s *Service) MayHave(ctx context.Context, id string, h sensitivity.Held) bool {
	rule, err := s.sensitiveData(ctx)
	if err == nil {
		var c *Connection
		if c, err = s.Get(ctx, id); err == nil {
			return rule.Permits(c.Location, h)
		}
	}
	log.Warn().Err(err).Str("model", id).Msg("Could not read where sensitive data may go, so it counts as not allowed")
	return false
}

// MayGoOn reports whether a chat on the connection id may go on with what holds h: there, or on the one the rule continues on when that one may have it. As MayHave it decides nothing.
func (s *Service) MayGoOn(ctx context.Context, id string, h sensitivity.Held) bool {
	if s.MayHave(ctx, id, h) {
		return true
	}
	rule, err := s.sensitiveData(ctx)
	return err == nil && rule.ContinueOn != "" && rule.ContinueOn != id && s.MayHave(ctx, rule.ContinueOn, h)
}
