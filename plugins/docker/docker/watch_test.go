package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scene is a few containers under a watch whose clock the test moves.
type scene struct {
	w   *watch
	now time.Time
	all []*containerInfo
}

func newScene(params map[string]any, all ...*containerInfo) *scene {
	s := &scene{w: newWatch(params), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), all: all}
	s.w.look(all, s.now)
	return s
}

// pass moves the clock in steps of half a minute, with something done before each, and returns the conditions told.
func (s *scene) pass(minutes int, each func()) []string {
	var told []string
	for range 2 * minutes {
		s.now = s.now.Add(30 * time.Second)
		if each != nil {
			each()
		}
		for _, ev := range s.w.look(s.all, s.now) {
			told = append(told, ev.Target.Name+" "+ev.Facts["condition"].(string))
		}
	}
	return told
}

func running(name string, labels map[string]string) *containerInfo {
	c := &containerInfo{ID: "id-" + name, Name: name}
	c.State.Status, c.State.StartedAt = "running", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	c.Config.Labels = labels
	return c
}

func (s *scene) exit(c *containerInfo, code int) {
	c.State.Status, c.State.ExitCode, c.State.FinishedAt = "exited", code, s.now
}

func TestStoppedByItself(t *testing.T) {
	a, done, asked, old := running("a", nil), running("job", nil), running("asked", nil), running("old", nil)
	old.State.Status, old.State.ExitCode, old.State.FinishedAt = "exited", 1, old.State.StartedAt.Add(time.Minute)
	s := newScene(nil, a, done, asked, old)
	s.exit(a, 137)
	a.State.OOMKilled = true
	s.exit(done, 0)
	s.exit(asked, 137)
	s.w.asked[asked.ID] = s.now
	assert.Empty(t, s.pass(5, nil), "not at once")
	assert.Equal(t, []string{"a stopped"}, s.pass(20, nil), "once")

	a.State.Status = "running"
	a.State.StartedAt = s.now
	assert.Empty(t, s.pass(1, nil))
	s.exit(a, 1)
	assert.Equal(t, []string{"a stopped"}, s.pass(10, nil), "again after it recovered")
	a.State.StartedAt = s.now
	s.exit(a, 1)
	assert.Equal(t, []string{"a stopped"}, s.pass(10, nil), "again when it ran and failed between two looks")
}

func TestCrashLoop(t *testing.T) {
	a := running("a", nil)
	s := newScene(nil, a)
	crash := func() { a.RestartCount++; a.State.Status = "restarting" }
	assert.Equal(t, []string{"a crash_loop"}, s.pass(15, crash))

	// One that starts badly and then holds is not a loop.
	b := running("b", nil)
	s = newScene(nil, b)
	b.RestartCount = 4
	assert.Empty(t, s.pass(2, nil))
	assert.Equal(t, []string(nil), s.pass(3, nil))
	assert.Empty(t, s.pass(30, nil), "four restarts at the start and then peace")
}

func TestDockerWasAway(t *testing.T) {
	loops, plain, before := running("loops", nil), running("plain", nil), running("before", nil)
	s := newScene(nil, loops, plain, before)
	crash := func() { loops.RestartCount++ }
	s.exit(before, 1)
	assert.ElementsMatch(t, []string{"before stopped", "loops crash_loop"}, s.pass(10, crash))

	lost := s.now
	s.now = s.now.Add(time.Minute)
	s.exit(plain, 137)
	loops.RestartCount = 0
	s.w.forgive(s.all, lost)
	assert.Empty(t, s.pass(20, crash), "one went down with Docker, the others are known")
}

func TestUnhealthyAndLimits(t *testing.T) {
	sick := func(name, project string) *containerInfo {
		c := running(name, map[string]string{labelProject: project})
		c.State.Health = &struct {
			Status        string
			FailingStreak int
			Log           []struct {
				End      time.Time
				ExitCode int
			}
		}{Status: "unhealthy"}
		return c
	}
	assert.Equal(t, []string{"a unhealthy", "b unhealthy"}, newScene(nil, sick("a", ""), sick("b", "")).pass(10, nil))
	assert.Equal(t, []string{"b unhealthy"}, newScene(map[string]any{"containers": []string{"p"}}, sick("a", ""), sick("b", "p")).pass(10, nil))
	assert.Empty(t, newScene(map[string]any{"conditions": []string{conditionStopped}}, sick("a", "")).pass(10, nil))
	assert.Empty(t, newScene(map[string]any{"for_minutes": int64(20)}, sick("a", "")).pass(10, nil))
}

// A project that starts, and one whose database is down, must not set off a message for every container.
func TestNoStorm(t *testing.T) {
	db := running("db", map[string]string{labelProject: "p", labelService: "db"})
	all := []*containerInfo{db}
	for _, n := range []string{"app", "worker", "web"} {
		all = append(all, running(n, map[string]string{labelProject: "p", labelService: n, labelDependsOn: "db:service_started:false"}))
	}
	s := newScene(nil)
	s.all = all
	crash := func() {
		for _, c := range all[1:] {
			c.RestartCount++
		}
	}
	assert.Empty(t, s.pass(4, crash), "starting up")
	assert.Empty(t, s.pass(10, nil), "and up")

	s.exit(db, 1)
	assert.Equal(t, []string{"db stopped"}, s.pass(15, crash), "the others only follow it")
	db.State.Status, db.State.StartedAt = "running", s.now
	assert.Empty(t, s.pass(2, crash), "they wait out Docker's delay")
	assert.Empty(t, s.pass(20, nil), "and are up")

	// Stopped by hand it is no trouble, but its apps still only follow it.
	s.exit(db, 0)
	s.w.asked[db.ID] = s.now
	assert.Empty(t, s.pass(20, crash))
	db.State.Status, db.State.StartedAt = "running", s.now.Add(time.Second)
	assert.Empty(t, s.pass(4, crash))
	assert.Equal(t, []string{"app crash_loop", "worker crash_loop", "web crash_loop"}, s.pass(3, crash), "told when it is back and they are not")
}

func TestARecreatedOrRemovedDatabase(t *testing.T) {
	service := func(name, needs string) *containerInfo {
		return running(name, map[string]string{labelProject: "p", labelService: name, labelDependsOn: needs})
	}
	db, api, web := service("db", ""), service("api", "db:service_started:false"), service("web", "api:service_started:false")
	s := newScene(nil, db, api, web)
	crash := func() { web.RestartCount++ }
	s.exit(db, 0)
	s.w.asked[db.ID] = s.now
	assert.Empty(t, s.pass(10, crash), "it needs the database through the api")
	s.all = []*containerInfo{api, web}
	assert.Empty(t, s.pass(10, crash), "removed")
	again := service("db", "")
	again.ID = "id-new"
	s.all = append(s.all, again)
	assert.Empty(t, s.pass(4, crash), "created anew")
	assert.Equal(t, []string{"web crash_loop"}, s.pass(4, crash))

	// A job that was done may be removed without silencing those that waited for it.
	job, app := service("job", ""), service("app", "job:service_completed_successfully:false")
	s = newScene(nil, job, app)
	s.exit(job, 0)
	assert.Empty(t, s.pass(1, nil))
	s.all = []*containerInfo{app}
	s.pass(1, nil)
	s.exit(app, 1)
	assert.Equal(t, []string{"app stopped"}, s.pass(10, nil))

	// Removed before a look saw that it was done, it silences them for a while and no longer.
	job, app = service("job", ""), service("app", "job:service_completed_successfully:false")
	s = newScene(nil, job, app)
	s.all = []*containerInfo{app}
	s.exit(app, 1)
	assert.Empty(t, s.pass(50, nil))
	assert.Equal(t, []string{"app stopped"}, s.pass(20, nil))
}

func TestWhatAnAppRanWithout(t *testing.T) {
	opt := running("opt", map[string]string{labelProject: "p", labelService: "opt"})
	app := running("app", map[string]string{labelProject: "p", labelService: "app", labelDependsOn: "opt:service_started:false"})
	opt.State.Status, opt.State.ExitCode, opt.State.FinishedAt = "exited", 137, app.State.StartedAt.Add(-time.Hour)
	s := newScene(nil, opt, app)
	s.exit(app, 1)
	assert.Equal(t, []string{"app stopped"}, s.pass(10, nil), "it did without")

	opt.State.FinishedAt = app.State.StartedAt.Add(time.Minute)
	app.State.Status, app.State.FinishedAt = "running", time.Time{}
	s = newScene(nil, opt, app)
	s.exit(app, 1)
	assert.Equal(t, []string{"app stopped"}, s.pass(10, nil), "nor did it mind when that went down")

	app.State.Status, app.State.FinishedAt = "running", time.Time{}
	opt.State.FinishedAt = time.Date(2026, 12, 1, 11, 59, 0, 0, time.UTC)
	s = newScene(nil, opt, app)
	s.exit(app, 1)
	assert.Empty(t, s.pass(10, nil), "it may have gone down with it")
}

func TestWatchHearsWhoStoppedIt(t *testing.T) {
	oldRetry, oldLook := retryEvery, lookEvery
	retryEvery, lookEvery = 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { retryEvery, lookEvery = oldRetry, oldLook })

	f := home(t)
	f.drop = make(chan struct{})
	f.events = `{"Type":"container","Action":"kill","Actor":{"ID":"c1","Attributes":{"signal":"1"}},"timeNano":1796000000000000000}
{"Type":"container","Action":"kill","Actor":{"ID":"c2","Attributes":{"signal":"15"}},"timeNano":1796000001000000000}
{"Type":"container","Action":"stop","Actor":{"ID":"c3","Attributes":{}},"timeNano":1796000002000000005}
`
	_, _, c, err := open(t.Context(), f.config())
	require.NoError(t, err)
	defer c.close()
	stops, hears := make(chan handStop), make(chan hearing)
	listen := func() (leave func()) {
		ctx, cancel := context.WithCancel(t.Context())
		left := make(chan struct{})
		go func() {
			defer close(left)
			c.follow(ctx, time.Now(), stops, hears)
		}()
		return func() { cancel(); <-left }
	}
	leave := listen()
	for range 2 {
		require.NoError(t, (<-hears).err)
		assert.Equal(t, handStop{"c2", time.Unix(1796000001, 0)}, <-stops)
		assert.Equal(t, handStop{"c3", time.Unix(1796000002, 5)}, <-stops)
		f.mu.Lock()
		close(f.drop)
		f.drop = make(chan struct{})
		f.mu.Unlock()
	}
	leave()
	var asked []string
	f.mu.Lock()
	for _, call := range f.calls {
		if strings.Contains(call, "/events") {
			asked = append(asked, call)
		}
	}
	f.calls = nil
	f.mu.Unlock()
	assert.Contains(t, asked[1], "since=1796000002", "it goes on from the last event")

	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	assert.NoError(t, (&Source{}).Watch(short, f.config(), triggerTrouble, nil, func(pluginsdk.TriggerEvent) error { return nil }))
	f.mu.Lock()
	assert.Greater(t, len(f.calls), 20)
	assert.Len(t, slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return !strings.Contains(c, "/events") }), 1, "one call is held")
	f.fail["/events"] = refusal{403, canary}
	f.mu.Unlock()

	err = (&Source{}).Watch(t.Context(), f.config(), triggerTrouble, nil, nil)
	assert.ErrorContains(t, err, "does not allow GET /events")
	f.mu.Lock()
	delete(f.fail, "/events")
	f.events = canary
	f.mu.Unlock()
	defer listen()()
	require.NoError(t, (<-hears).err)
	assert.ErrorIs(t, (<-hears).err, errAnswer)
	require.NoError(t, pluginsdk.ValidateTriggers((&Source{}).Triggers()))
}

func TestEventsCarryNoSecret(t *testing.T) {
	c := running("a", map[string]string{labelProject: "p", "key": canary})
	c.Config.Env, c.State.Error, c.Config.Image = []string{"A=" + canary}, canary, "app:1"
	h := &history{trouble: conditionStopped}
	ev, err := pluginsdk.CheckTriggerEvent((&Source{}).Triggers()[0], h.event(c, time.Now()))
	require.NoError(t, err)
	assert.NotContains(t, ev.Facts, canary)
	for _, v := range ev.Facts {
		assert.NotEqual(t, canary, v)
	}
}

// An agent that such an event started may change only what the event is about, and Marmot compares the parameter called name and the end of the plan's target with it.
func TestAnEventAndAPlanNameTheSameThing(t *testing.T) {
	plan, err := planOf(t, home(t), toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	target := (&history{trouble: conditionLoop}).event(running("vpn", nil), time.Now()).Target
	assert.Equal(t, target.Kind, plan.TargetKind)
	assert.Equal(t, "container/"+target.Name, plan.Target)
	for _, spec := range (&Source{}).Tools() {
		assert.Equal(t, "name", spec.Params[0].Name, spec.Name)
	}
}

func TestTheFilterHasNoWatcherLeft(t *testing.T) {
	f := home(t)
	f.fail["/events"] = refusal{503, canary}
	err := (&Source{}).Watch(t.Context(), f.config(), triggerTrouble, nil, nil)
	assert.ErrorContains(t, err, "the endpoint is busy", "another proxy gives no number")
	f.watchers = "8"
	err = (&Source{}).Watch(t.Context(), f.config(), triggerTrouble, nil, nil)
	assert.EqualError(t, err, "The Docker filter serves 8 watchers at a time")
}

// While Docker is out of reach a watch ends and says so, so that Marmot can show it. The next one goes on from what it knew: a crash that waited to be told is told, and one that was told is not told again.
func TestAWatchThatLosesDockerHandsOnWhatItKnew(t *testing.T) {
	oldRetry, oldLook, oldGiveUp := retryEvery, lookEvery, giveUpAfter
	retryEvery, lookEvery, giveUpAfter = 5*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { retryEvery, lookEvery, giveUpAfter = oldRetry, oldLook, oldGiveUp })

	f := newFake(t)
	f.drop = make(chan struct{})
	exited := func(id, name string) obj {
		return container(id, name, name, nil, func(c obj) {
			c["State"] = obj{"Status": "exited", "ExitCode": 1, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T11:00:00Z"}
		})
	}
	f.containers = []obj{container("a", "waits", "x", nil, nil), container("b", "told", "x", nil, nil), container("c", "later", "x", nil, nil)}
	away := func(is bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, path := range []string{"/events", "/containers/json", "/version"} {
			delete(f.fail, path)
			if is {
				f.fail[path] = refusal{502, canary}
			}
		}
		if is {
			close(f.drop)
			f.drop = make(chan struct{})
		}
	}
	params := map[string]any{"for_minutes": int64(1)}
	key := memoryKey(f.config(), params)
	s := &Source{}
	var told []string
	watch := func(ctx context.Context) error {
		return s.Watch(ctx, f.config(), triggerTrouble, params, func(ev pluginsdk.TriggerEvent) error {
			told = append(told, ev.Target.Name)
			return nil
		})
	}

	ended := make(chan error, 1)
	go func() { ended <- watch(t.Context()) }()
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	f.containers[0], f.containers[1] = exited("a", "waits"), exited("b", "told")
	f.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	away(true)
	assert.ErrorContains(t, <-ended, "the filter in front of Docker got no usable answer")
	assert.ErrorContains(t, watch(t.Context()), "the filter in front of Docker got no usable answer", "and again at once while it is away")

	w := s.memory.take(key)
	require.NotNil(t, w, "a try that did not reach Docker keeps it")
	assert.Equal(t, conditionStopped, w.seen["a"].trouble)
	w.seen["a"].troubleSince, w.seen["b"].troubleSince = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	w.seen["b"].told = conditionStopped
	s.memory.keep(key, w)

	f.mu.Lock()
	f.containers[2] = exited("c", "later")
	f.containers[2]["State"].(obj)["FinishedAt"] = time.Now().Format(time.RFC3339Nano)
	f.mu.Unlock()
	away(false)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	require.NoError(t, watch(ctx))
	assert.Equal(t, []string{"waits"}, told)
	assert.True(t, w.lostAt.IsZero())
	assert.Equal(t, "", w.seen["c"].trouble, "it went down while nobody could look")
	assert.Nil(t, s.memory.take(key), "nothing is left behind")
}

func TestAWatchBearsAShortGap(t *testing.T) {
	w := newWatch(nil)
	assert.False(t, w.lostFor(time.Hour, time.Now()))
	first := w.lostAt
	assert.False(t, w.lostFor(time.Hour, time.Now()))
	assert.Equal(t, first, w.lostAt)
	earlier := first.Add(-time.Minute)
	assert.True(t, w.lostFor(time.Minute, earlier), "a call that hangs tells of a gap that began before it")
	assert.Equal(t, earlier, w.lostAt)
}

func TestWatchesOfDifferentPipelinesShareNothing(t *testing.T) {
	var m memory
	one, two := memoryKey(pluginsdk.RawConfig{"host": "a"}, nil), memoryKey(pluginsdk.RawConfig{"host": "b"}, nil)
	first, second := newWatch(nil), newWatch(nil)
	m.keep(one, first)
	m.keep(one, second)
	assert.Nil(t, m.take(two))
	assert.Same(t, second, m.take(one))
	assert.Same(t, first, m.take(one))
	assert.Nil(t, m.take(one))
}

func TestAWatchBeginsOnlyWithADockerThatAnswers(t *testing.T) {
	old := answerWithin
	answerWithin = 20 * time.Millisecond
	t.Cleanup(func() { answerWithin = old })
	done := make(chan struct{})
	hangs := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-done }))
	defer hangs.Close()
	defer close(done)
	err := (&Source{}).Watch(t.Context(), pluginsdk.RawConfig{"host": hangs.Listener.Addr().String()}, triggerTrouble, nil, nil)
	assert.ErrorContains(t, err, "did not answer in time")
}

// A call for events that ran out of time may have been dead since it began. One that Docker ended was alive until then.
func TestFollowSaysSinceWhenItMayHaveMissedSomething(t *testing.T) {
	oldRetry, oldHold := retryEvery, holdFor
	retryEvery, holdFor = 5*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { retryEvery, holdFor = oldRetry, oldHold })
	for name, ends := range map[string]bool{"held in silence": false, "ended by Docker": true} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.drop = make(chan struct{})
			_, _, c, err := open(t.Context(), f.config())
			require.NoError(t, err)
			defer c.close()
			stops, hears := make(chan handStop), make(chan hearing)
			ctx, cancel := context.WithCancel(t.Context())
			left := make(chan struct{})
			go func() { defer close(left); c.follow(ctx, time.Now(), stops, hears) }()
			defer func() { cancel(); <-left }()
			require.NoError(t, (<-hears).err)
			answered := time.Now()
			f.mu.Lock()
			f.fail["/events"] = refusal{502, canary}
			f.mu.Unlock()
			time.Sleep(100 * time.Millisecond)
			if ends {
				close(f.drop)
			}
			h := <-hears
			require.Error(t, h.err)
			if ends {
				assert.WithinRange(t, h.sure, answered.Add(50*time.Millisecond), time.Now())
			} else {
				assert.WithinDuration(t, silentSince(answered), h.sure, 50*time.Millisecond)
			}
		})
	}
}

// A look that hangs says nothing of when Docker fell silent, so the gap begins at the last look that worked.
func TestALookThatHangsCountsFromTheLastGoodOne(t *testing.T) {
	oldLook, oldWithin, oldGiveUp := lookEvery, answerWithin, giveUpAfter
	lookEvery, answerWithin, giveUpAfter = 200*time.Millisecond, 100*time.Millisecond, -time.Hour
	t.Cleanup(func() { lookEvery, answerWithin, giveUpAfter = oldLook, oldWithin, oldGiveUp })
	f := newFake(t)
	f.drop = make(chan struct{})
	looks := 0
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			if looks++; looks > 1 {
				time.Sleep(150 * time.Millisecond)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		f.serve(t, w, r)
	}))
	defer slow.Close()
	raw := f.config()
	raw["host"] = slow.Listener.Addr().String()
	s := &Source{}
	began := time.Now()
	require.Error(t, s.Watch(t.Context(), raw, triggerTrouble, nil, nil))
	w := s.memory.take(memoryKey(raw, nil))
	require.NotNil(t, w)
	assert.WithinDuration(t, silentSince(began), w.lostAt, 100*time.Millisecond)
}
