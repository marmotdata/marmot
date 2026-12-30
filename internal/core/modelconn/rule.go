package modelconn

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// SensitiveDataKey is the instance_settings key that holds SensitiveData.
const SensitiveDataKey = "models.sensitive_data"

const (
	// AllowedPerModel leaves it to each connection's PrivateData, and lets it go to local and private models where that says nothing. It holds until somebody chooses another.
	AllowedPerModel = "per_model"
	// AllowedLocalPrivate lets sensitive data go to local and private models.
	AllowedLocalPrivate = "local_private"
	// AllowedLocal lets it go to local models only.
	AllowedLocal = "local"
	// AllowedAny lets it go to every model, which turns the rule off.
	AllowedAny = "any"

	// UntracedSensitive counts text that cannot be traced to the catalogue as sensitive. It is the default.
	UntracedSensitive = "sensitive"
	// UntracedAllowed lets such text go to every model.
	UntracedAllowed = "allowed"
)

// SensitiveData is the instance's rule for where sensitive data may go. An empty field means its default.
type SensitiveData struct {
	Allowed  string `json:"allowed"`
	Untraced string `json:"untraced"`
	// ContinueOn is the connection to go on with when the one in use may not receive something; empty means to stop.
	ContinueOn string `json:"continue_on"`
	// Chosen is set once someone has chosen the rule, and not while it only keeps what an upgrade found.
	Chosen bool `json:"chosen"`
}

// Permits reports whether c may be sent a context that holds h. The stricter of the rule and the connection's own PrivateData wins, and a value of either that Marmot does not know permits only what is clean.
func (r SensitiveData) Permits(c Connection, h sensitivity.Held) bool {
	if h.Class.Known() == sensitivity.Clean {
		return true
	}
	if c.PrivateData != "" && c.PrivateData != PrivateDataAllowed {
		return false
	}
	if h.Class.Known() == sensitivity.UntracedText && r.Untraced == UntracedAllowed {
		return true
	}
	l := c.Location
	switch r.Allowed {
	case AllowedAny:
		return true
	case AllowedPerModel, "":
		return c.PrivateData == PrivateDataAllowed || l.Effective() != LocationExternal
	case AllowedLocalPrivate:
		return l.Effective() != LocationExternal
	case AllowedLocal:
		return l.Effective() == LocationLocal
	}
	return false
}

// permitsSensitive reports whether sensitive data may go to c.
func (r SensitiveData) permitsSensitive(c Connection) bool {
	return r.Permits(c, sensitivity.Held{Class: sensitivity.Sensitive})
}

// check refuses values Marmot does not know. Its errors do not repeat them.
func (r SensitiveData) check() error {
	switch r.Allowed {
	case "", AllowedPerModel, AllowedLocalPrivate, AllowedLocal, AllowedAny:
	default:
		return invalid("allowed", "choose per_model, local_private, local or any")
	}
	switch r.Untraced {
	case "", UntracedSensitive, UntracedAllowed:
	default:
		return invalid("untraced", "choose sensitive or allowed")
	}
	return nil
}

const continueOnNotAllowed = "choose a model that may receive sensitive data under this rule"

// SensitiveDataState is the rule in force and where each part of it comes from.
type SensitiveDataState struct {
	SensitiveData
	// AllowedFromConfig, UntracedFromConfig and ContinueOnFromConfig are set when Marmot's configuration fixes that part, so it cannot be changed here.
	AllowedFromConfig    bool `json:"allowed_from_config,omitempty"`
	UntracedFromConfig   bool `json:"untraced_from_config,omitempty"`
	ContinueOnFromConfig bool `json:"continue_on_from_config,omitempty"`
	// ContinueOnRemoved is set when the model to go on with is no longer connected, and ContinueOnNotAllowed when the rule no longer lets sensitive data go to it. Either way Marmot stops instead of going on.
	ContinueOnRemoved    bool `json:"continue_on_removed,omitempty"`
	ContinueOnNotAllowed bool `json:"continue_on_not_allowed,omitempty"`
} // @name ModelSensitiveDataState

func (s *Service) fixedSensitiveData() SensitiveData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.fixedRule
}

func (s *Service) storedSensitiveData(ctx context.Context) (SensitiveData, error) {
	var r SensitiveData
	if _, err := s.settings.Get(ctx, SensitiveDataKey, &r); err != nil {
		return SensitiveData{}, fmt.Errorf("reading where sensitive data may go: %w", err)
	}
	return r, nil
}

// sensitiveData is the rule in force: each part from the configuration when it sets one, otherwise as chosen in the console, with the defaults filled in.
func (s *Service) sensitiveData(ctx context.Context) (SensitiveData, error) {
	r, err := s.storedSensitiveData(ctx)
	if err != nil {
		return SensitiveData{}, err
	}
	fixed := s.fixedSensitiveData()
	r.Allowed = cmp.Or(fixed.Allowed, r.Allowed, AllowedPerModel)
	r.Untraced = cmp.Or(fixed.Untraced, r.Untraced, UntracedSensitive)
	r.ContinueOn = cmp.Or(fixed.ContinueOn, r.ContinueOn)
	r.Chosen = r.Chosen || fixed.Allowed != ""
	return r, nil
}

// SensitiveDataState returns the rule in force and what is wrong with it, if anything.
func (s *Service) SensitiveDataState(ctx context.Context) (SensitiveDataState, error) {
	r, err := s.sensitiveData(ctx)
	if err != nil {
		return SensitiveDataState{}, err
	}
	fixed := s.fixedSensitiveData()
	st := SensitiveDataState{SensitiveData: r, AllowedFromConfig: fixed.Allowed != "", UntracedFromConfig: fixed.Untraced != "", ContinueOnFromConfig: fixed.ContinueOn != ""}
	if r.ContinueOn == "" {
		return st, nil
	}
	c, err := s.Get(ctx, r.ContinueOn)
	switch {
	case errors.Is(err, ErrNotFound):
		st.ContinueOnRemoved = true
	case err != nil:
		return SensitiveDataState{}, err
	default:
		st.ContinueOnNotAllowed = !r.permitsSensitive(*c)
	}
	return st, nil
}

// SetSensitiveData chooses where sensitive data may go, in full: an empty Allowed means local_private and an empty Untraced sensitive. A part the configuration sets must be sent as it is, and the choice stored under it is kept, so it applies again if the configuration stops setting it.
func (s *Service) SetSensitiveData(ctx context.Context, r SensitiveData, by string) (SensitiveDataState, error) {
	r.ContinueOn = strings.TrimSpace(r.ContinueOn)
	if err := r.check(); err != nil {
		return SensitiveDataState{}, err
	}
	r.Allowed, r.Untraced = cmp.Or(r.Allowed, AllowedLocalPrivate), cmp.Or(r.Untraced, UntracedSensitive)
	stored, err := s.storedSensitiveData(ctx)
	if err != nil {
		return SensitiveDataState{}, err
	}
	fixed := s.fixedSensitiveData()
	for _, f := range []struct {
		setting, fixed, given string
		stored                *string
	}{
		{settingAllowed, fixed.Allowed, r.Allowed, &stored.Allowed},
		{settingUntraced, fixed.Untraced, r.Untraced, &stored.Untraced},
		{settingContinueOn, fixed.ContinueOn, r.ContinueOn, &stored.ContinueOn},
	} {
		switch {
		case f.fixed == "":
			*f.stored = f.given
		case f.given != f.fixed:
			return SensitiveDataState{}, &FixedDefaultError{Setting: f.setting}
		}
	}
	if r.ContinueOn != "" && fixed.ContinueOn == "" {
		c, err := s.Get(ctx, r.ContinueOn)
		if errors.Is(err, ErrNotFound) {
			return SensitiveDataState{}, invalid("continue_on", "choose a connected model")
		}
		if err != nil {
			return SensitiveDataState{}, err
		}
		if !r.permitsSensitive(*c) {
			return SensitiveDataState{}, invalid("continue_on", continueOnNotAllowed)
		}
	}
	stored.Chosen = true
	if stored.Allowed == AllowedPerModel {
		// Left empty, so that the release before this one, which does not know the value, still lets it go to local and private models
		stored.Allowed = ""
	}
	if err := s.settings.Set(ctx, SensitiveDataKey, stored, by); err != nil {
		return SensitiveDataState{}, fmt.Errorf("saving where sensitive data may go: %w", err)
	}
	return s.SensitiveDataState(ctx)
}
