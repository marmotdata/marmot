// Package taskstest gives tests the models a task runs on, behind the real gate.
package taskstest

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Settings are what an administrator would have set. No rule at all lets sensitive data go anywhere, for tests of everything else.
type Settings struct {
	Rule     modelconn.SensitiveData
	Defaults modelconn.Defaults
	// Classifier tells sensitive data from the rest. Nil counts everything as sensitive.
	Classifier sensitivity.Classifier
}

// Connected is a service with these connections. With no db the gate counts nothing.
func Connected(db *pgxpool.Pool, set Settings, all ...*modelconn.Resolved) *modelconn.Service {
	if set.Rule == (modelconn.SensitiveData{}) {
		set.Rule.Allowed = modelconn.AllowedAny
	}
	s := modelconn.NewService(db, fixed{modelconn.SensitiveDataKey: set.Rule, modelconn.SettingsKey: set.Defaults}, nil)
	s.SetClassifier(set.Classifier)
	for _, m := range all {
		if err := s.AddProvided(modelconn.Provided{Connection: m.Connection, Build: func(modelconn.Purpose) (llm.ChatModel, error) { return m.Model, nil }}); err != nil {
			panic(err)
		}
	}
	return s
}

// Finder finds one model, whatever it is asked for.
type Finder interface {
	Resolve(ctx context.Context, p modelconn.Purpose, id string) (*modelconn.Resolved, error)
}

// Through puts the default model of a Finder, as it is at each call, behind the real gate with no rule. It counts nothing.
type Through struct{ Finder }

func (t Through) service(ctx context.Context) (*modelconn.Service, error) {
	m, err := t.Resolve(ctx, modelconn.PurposeTasks, "")
	if err != nil {
		return nil, err
	}
	return Connected(nil, Settings{Defaults: modelconn.Defaults{ChatModelID: m.Connection.ID, TasksModelID: m.Connection.ID}}, m), nil
}

// Open implements modelconn.Gate.
func (t Through) Open(ctx context.Context, o modelconn.Opening) (modelconn.Session, error) {
	s, err := t.service(ctx)
	if err != nil {
		return nil, err
	}
	return s.Open(ctx, o)
}

// ForAgent implements tasks.Models.
func (t Through) ForAgent(ctx context.Context, run, planning, fallback string) (modelconn.AgentModels, error) {
	s, err := t.service(ctx)
	if err != nil {
		return modelconn.AgentModels{}, err
	}
	return s.ForAgent(ctx, run, planning, fallback)
}

// MayHave implements tasks.Models.
func (t Through) MayHave(ctx context.Context, id string, h sensitivity.Held) bool {
	s, err := t.service(ctx)
	return err == nil && s.MayHave(ctx, id, h)
}

// fixed are instance settings that nobody changes.
type fixed map[string]any

func (s fixed) Get(_ context.Context, key string, dst any) (bool, error) {
	v, ok := s[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, dst)
}

func (fixed) Set(context.Context, string, any, string) error {
	return errors.New("these settings do not change")
}
