package tasks

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
)

func TestAgentsAreCountedByTheModelsTheyName(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	for name, slots := range map[string][3]string{
		"none": {}, "run": {"a"}, "twice": {"a", "b", "a"}, "planning": {"", "b", ""}, "fallback": {"b", "", "c"},
	} {
		in := ordersTask()
		in.Name = name
		task, err := h.svc.Create(ctx, h.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.store.db.Exec(ctx, `UPDATE tasks SET model_connection_id = $2, planning_model_connection_id = $3, fallback_model_connection_id = $4 WHERE id = $1`, task.ID, slots[0], slots[1], slots[2]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.svc.CountByModel(ctx)
	if err != nil || !maps.Equal(got, map[string]int{"a": 2, "b": 3, "c": 1}) {
		t.Errorf("counts: %v %v", got, err)
	}
}

func TestOnlyAgentsWhoseResultsSomeoneMayReadAreNamed(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := &user.User{ID: bobID, Username: "bob", Active: true, Roles: asRole("user")}
	h.addUser(t, bob)
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{task.ID, "00000000-0000-4000-8000-000000000000"}
	for who, c := range map[string]struct {
		by   *user.User
		want map[string]string
	}{
		"its owner":     {h.users.byID[h.alice.Principal.ID()], map[string]string{task.ID: task.Name}},
		"somebody else": {bob, map[string]string{}},
		"an admin":      {&user.User{ID: "6f1c1c1e-0000-4000-8000-0000000000ad", Username: "root", Active: true, Roles: asRole("admin")}, map[string]string{task.ID: task.Name}},
	} {
		got, err := h.svc.ReadableNames(ctx, asUser(c.by), ids)
		if err != nil || !maps.Equal(got, c.want) {
			t.Errorf("%s: %v %v", who, got, err)
		}
	}
	if got, err := h.svc.ReadableNames(ctx, nil, ids); err != nil || len(got) != 0 {
		t.Errorf("nobody: %v %v", got, err)
	}
}

type stoppingModels struct {
	*fakeModels
	stop modelconn.Stop
	err  error
}

func (m *stoppingModels) Stops(context.Context) (modelconn.Stop, error) { return m.stop, m.err }

func TestCapabilitiesSayWhatNoModelMayRead(t *testing.T) {
	h := newHarness(t)
	m := &stoppingModels{fakeModels: h.models}
	h.svc.models = m
	for stop, want := range map[modelconn.Stop]bool{modelconn.StopsNothing: false, modelconn.StopsSensitive: true, modelconn.StopsUntraced: true} {
		m.stop = stop
		if c := h.svc.Capabilities(t.Context()); c.SensitiveDataBlocked != want || c.SensitiveDataReason != string(stop) || !c.Enabled {
			t.Errorf("%q: %+v", stop, c)
		}
	}
	m.err = errors.New("the database is down")
	if c := h.svc.Capabilities(t.Context()); c.SensitiveDataBlocked || !c.Enabled {
		t.Errorf("not known: %+v", c)
	}
}
