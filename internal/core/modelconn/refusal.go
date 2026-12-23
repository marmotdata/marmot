package modelconn

import (
	"context"
	"time"
)

// Refusal is data the gate did not send to a connection, with nothing of the data in it.
type Refusal struct {
	Connection Connection
	Reason     Reason
	// FixedBy is the setting that has to change in the configuration for the rule to let the data through, or empty when that is chosen in Marmot.
	FixedBy string
}

const refusalTimeout = 10 * time.Second

// OnRefusal has tell called for each refusal that whoever manages the models can do something about. It is set before the first model is opened, and tell decides who hears of it and how often. A history nobody recorded the state of is left out, since a new conversation puts that right.
func (s *Service) OnRefusal(tell func(ctx context.Context, r Refusal)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRefusal = tell
}

// refused passes a refusal on. What was asked may be cancelled meanwhile, and the refusal happened all the same.
func (s *Service) refused(ctx context.Context, r Refusal) {
	s.mu.RLock()
	tell := s.onRefusal
	s.mu.RUnlock()
	if tell == nil || r.Reason == ReasonUnrecorded {
		return
	}
	switch fixed := s.fixedSensitiveData(); {
	case r.Reason == ReasonUntraced && fixed.Untraced != "":
		r.FixedBy = settingUntraced
	case r.Reason != ReasonUntraced && fixed.Allowed != "":
		r.FixedBy = settingAllowed
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalTimeout)
	defer cancel()
	tell(ctx, r)
}
