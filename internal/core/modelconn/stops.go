package modelconn

import (
	"context"
	"slices"
)

// Stop is the data no connected model may receive, so whatever reads it stops there.
type Stop string

const (
	// StopsNothing is an instance where some model may receive everything, or where none is connected.
	StopsNothing Stop = ""
	// StopsSensitive is one where data marked sensitive stops the work.
	StopsSensitive Stop = "sensitive"
	// StopsUntraced is one where data that cannot be traced to the catalogue, such as a tool's output or an alert, stops it as well.
	StopsUntraced Stop = "untraced"
)

// Stops says which data no connected model may receive under the rule in force, so people hear of it before an agent of theirs stops on it.
func (s *Service) Stops(ctx context.Context) (Stop, error) {
	rule, err := s.sensitiveData(ctx)
	if err != nil {
		return StopsNothing, err
	}
	all, err := s.List(ctx)
	if err != nil {
		return StopsNothing, err
	}
	switch {
	case len(all) == 0 || slices.ContainsFunc(all, func(c Connection) bool { return rule.permitsSensitive(c.Location) }):
		return StopsNothing, nil
	case rule.Untraced == UntracedAllowed:
		return StopsSensitive, nil
	}
	return StopsUntraced, nil
}
