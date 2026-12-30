package assistant

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/settings"
)

// settingsKey holds Settings in the instance settings.
const settingsKey = "assistant.settings"

// Bounds on how long a conversation is kept after it was last written in.
const (
	DefaultRetentionDays = 30
	MinRetentionDays     = 1
	MaxRetentionDays     = 365
	// sweepInterval is how often old conversations are looked for, so one goes at most this long after its time.
	sweepInterval = time.Hour
)

// Settings are the assistant's instance settings, which an administrator changes in Settings.
type Settings struct {
	// RetentionDays is how many days a conversation is kept after it was last written in. Continuing one starts its count again.
	RetentionDays int `json:"retention_days" minimum:"1" maximum:"365"`
} // @name AssistantSettings

// DefaultSettings are the settings of an instance that never saved any.
func DefaultSettings() Settings {
	return Settings{RetentionDays: DefaultRetentionDays}
}

// WithSettings gives the assistant the instance settings, where an administrator's choices are kept. Without them the defaults apply.
func (s *Service) WithSettings(st settings.Store) *Service {
	s.settings = st
	return s
}

// Settings returns the assistant's settings, or the defaults when none were saved.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	out := DefaultSettings()
	if s.settings == nil {
		return out, nil
	}
	if _, err := s.settings.Get(ctx, settingsKey, &out); err != nil {
		return DefaultSettings(), err
	}
	if out.RetentionDays < MinRetentionDays || out.RetentionDays > MaxRetentionDays {
		out.RetentionDays = DefaultRetentionDays
	}
	return out, nil
}

// SaveSettings checks and keeps the assistant's settings.
func (s *Service) SaveSettings(ctx context.Context, in Settings, updatedBy string) (Settings, error) {
	if in.RetentionDays < MinRetentionDays || in.RetentionDays > MaxRetentionDays {
		return Settings{}, fmt.Errorf("%w: conversations are kept for %d to %d days", ErrInvalid, MinRetentionDays, MaxRetentionDays)
	}
	if s.settings == nil {
		return Settings{}, ErrUnavailable
	}
	if err := s.settings.Set(ctx, settingsKey, in, updatedBy); err != nil {
		return Settings{}, err
	}
	return in, nil
}

// DeleteAll removes every one of the person's conversations, except one Marmot is answering in at that moment. What the assistant did in them stays in the audit log.
func (s *Service) DeleteAll(ctx context.Context, userID string) (int64, error) {
	n, err := s.store.deleteAllConversations(ctx, userID, s.now())
	if err != nil {
		return 0, err
	}
	s.audit(ctx, userID, "", "", "conversations_cleared", map[string]any{"count": n})
	return n, nil
}

// Sweep removes every conversation nobody has written in for the retention period at now.
func (s *Service) Sweep(ctx context.Context, now time.Time) (int64, error) {
	st, err := s.Settings(ctx)
	if err != nil {
		return 0, err
	}
	return s.store.deleteStale(ctx, now.AddDate(0, 0, -st.RetentionDays), now)
}

// Start begins removing old conversations hourly and closing the changes of processes that were killed each minute, on one replica at a time.
func (s *Service) Start(ctx context.Context) {
	s.sweeper = background.NewSingletonTask(background.SingletonConfig{
		Name:         "assistant-retention",
		DB:           s.store.db,
		Interval:     sweepInterval,
		InitialDelay: 5 * time.Minute,
		TaskFn: func(ctx context.Context) error {
			n, err := s.Sweep(ctx, s.now())
			if err != nil {
				return err
			}
			if n > 0 {
				log.Info().Int64("conversations", n).Msg("Deleted old conversations with Marmot")
			}
			return nil
		},
	})
	s.sweeper.Start(ctx)
	s.closer = background.NewSingletonTask(background.SingletonConfig{
		Name:         "assistant-killed-changes",
		DB:           s.store.db,
		Interval:     time.Minute,
		InitialDelay: 5 * time.Second,
		TaskFn: func(ctx context.Context) error {
			if err := s.CloseKilled(ctx); !errors.Is(err, errNoAPI) {
				return err
			}
			return nil
		},
	})
	s.closer.Start(ctx)
}

// Stop ends what Start began.
func (s *Service) Stop() {
	if s.sweeper != nil {
		s.sweeper.Stop()
		s.closer.Stop()
	}
}
