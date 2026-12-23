package docker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// Docker keeps who stopped a container while nobody listened. A watch that goes on has to hear that before it tells what waited, or it reports a container stopped by hand.
func TestAWatchThatGoesOnHearsBeforeItTells(t *testing.T) {
	f := newFake(t)
	f.containers = []obj{container("a", "byhand", "x", nil, func(c obj) {
		c["State"] = obj{"Status": "exited", "ExitCode": 137, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T11:00:00Z"}
	})}
	stopped, err := json.Marshal(obj{"Action": "stop", "Actor": obj{"ID": "a"}, "timeNano": time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC).UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	f.events = string(stopped) + "\n"

	w := newWatch(nil)
	w.begun, w.lostAt = true, time.Now().Add(-10*time.Minute)
	w.seen["a"] = &history{trouble: conditionStopped, troubleSince: time.Now().Add(-11 * time.Minute), unwell: true, started: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := &Source{}
	s.memory.keep(memoryKey(f.config(), nil), w)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	assert.NoError(t, s.Watch(ctx, f.config(), triggerTrouble, nil, func(ev pluginsdk.TriggerEvent) error {
		t.Errorf("told %s, which was stopped by hand", ev.Target.Name)
		return nil
	}))
}

func TestAContainerMadeAndDownWhileDockerWasAwayIsNoNews(t *testing.T) {
	s := newScene(nil, running("a", nil))
	lostAt := s.now
	s.now = s.now.Add(3 * time.Minute)
	made := running("made", nil)
	made.State.StartedAt = s.now
	s.exit(made, 137)
	s.all = append(s.all, made)
	s.now = s.now.Add(3 * time.Minute)
	s.w.forgive(s.all, lostAt.Add(-dockerStops))
	assert.Empty(t, s.pass(20, nil), "it went down while nobody could look")
}

// With live-restore a container runs on while Docker restarts, and only its health check begins anew.
func TestAnUnhealthyContainerIsNotToldAgainBecauseDockerRestarted(t *testing.T) {
	a := running("a", nil)
	is := func(health string) {
		if err := json.Unmarshal([]byte(`{"State":{"Health":{"Status":"`+health+`"}}}`), a); err != nil {
			t.Fatal(err)
		}
	}
	is("unhealthy")
	s := newScene(nil, a)
	assert.Equal(t, []string{"a unhealthy"}, s.pass(10, nil))
	is("starting")
	assert.Empty(t, s.pass(1, nil))
	is("unhealthy")
	assert.Empty(t, s.pass(20, nil), "it never was well in between")
}
