package localrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run the supervisor in a synctest bubble, whose clock moves only when everything in it waits, so minutes of supervision take no time and every deadline is exact.

// world is the one lock and the children of every replica in a test.
type world struct {
	mu sync.Mutex
	// holder is the lease that has the lock.
	holder   *fakeLease
	alive    int
	maxAlive int
	starts   []time.Time
	kills    []time.Time
	stops    int
	behave   func(c *fakeChild)
	// onStop, when set, is what a child still does once asked to stop.
	onStop func()
}

type fakeLease struct {
	w *world
	// broken fails every check; hang makes a check wait for its context.
	broken, hang bool
}

func (l *fakeLease) Check(ctx context.Context) error {
	l.w.mu.Lock()
	broken, hang := l.broken, l.hang
	l.w.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if broken {
		return errors.New("connection lost")
	}
	return nil
}

func (l *fakeLease) Release() {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	if l.w.holder == l {
		l.w.holder = nil
	}
}

type fakeLocker struct {
	w   *world
	err error
}

func (f *fakeLocker) TryLock(context.Context) (lease, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if f.w.holder != nil {
		return nil, errHeld
	}
	f.w.holder = &fakeLease{w: f.w}
	return f.w.holder, nil
}

// lose has Postgres drop the holder's connection: the lock is free at once and the holder finds out at its next check.
func (w *world) lose(hang bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holder.broken, w.holder.hang = !hang, hang
	w.holder = nil
}

type fakeChild struct {
	w      *world
	report func(report)
	done   chan struct{}
	once   sync.Once
}

func (c *fakeChild) end() {
	c.once.Do(func() {
		c.w.mu.Lock()
		c.w.alive--
		c.w.mu.Unlock()
		close(c.done)
	})
}

func (c *fakeChild) Kill() {
	c.w.mu.Lock()
	c.w.kills = append(c.w.kills, time.Now())
	c.w.mu.Unlock()
	c.end()
}

func (c *fakeChild) Stop(context.Context) {
	c.w.mu.Lock()
	c.w.stops++
	onStop := c.w.onStop
	c.w.mu.Unlock()
	if onStop != nil {
		onStop()
	}
	c.end()
}
func (c *fakeChild) Done() <-chan struct{} { return c.done }

func (w *world) start(_ *frame, onReport func(report)) (child, error) {
	c := &fakeChild{w: w, report: onReport, done: make(chan struct{})}
	w.mu.Lock()
	w.alive++
	w.maxAlive = max(w.maxAlive, w.alive)
	w.starts = append(w.starts, time.Now())
	behave := w.behave
	w.mu.Unlock()
	go func() {
		if behave != nil {
			behave(c)
			return
		}
		onReport(report{Event: reportConnected})
	}()
	return c, nil
}

func (w *world) counts() (alive, starts, kills int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.alive, len(w.starts), len(w.kills)
}

type fakeBackend struct {
	mu     sync.Mutex
	w      wanted
	isOpen bool
	opens  int
	ends   int
}

func (b *fakeBackend) want(context.Context) (*wanted, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.w
	return &w, nil
}

func (b *fakeBackend) held(context.Context) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.w.held, nil
}

func (b *fakeBackend) turnOn(fingerprint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.w = wanted{pipelines: []pipeline{{Name: "p"}}, fingerprint: fingerprint}
}

func (b *fakeBackend) turnOff() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.w = wanted{}
}

func (b *fakeBackend) open(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.isOpen = true
	b.opens++
	return nil
}

func (b *fakeBackend) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.isOpen = false
}

func (b *fakeBackend) opened() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isOpen
}
func (b *fakeBackend) openOnEveryReplica() bool { return false }
func (b *fakeBackend) tookLock()                {}
func (b *fakeBackend) prepare(context.Context, *wanted) (*frame, error) {
	return &frame{}, nil
}
func (b *fakeBackend) auditHead(string, string, int64) {}
func (b *fakeBackend) ended() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ends++
}

func (w *world) replica(t *testing.T) (*supervisor, *fakeBackend, func()) {
	t.Helper()
	b := &fakeBackend{}
	s := newSupervisor(b, &fakeLocker{w: w}, w.start)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.run(ctx) }()
	return s, b, func() { cancel(); <-done }
}

func TestNothingStartsUntilSomethingIsSwitchedOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		s, b, stop := w.replica(t)
		defer stop()

		time.Sleep(time.Hour)
		alive, starts, _ := w.counts()
		assert.Zero(t, alive+starts, "no child")
		assert.Nil(t, w.holder, "no lock")
		assert.Zero(t, b.opens, "no listener")
		assert.Equal(t, StatusIdle, s.current().Status)

		b.turnOn("a")
		time.Sleep(pollInterval + takeoverWait + time.Second)
		alive, _, _ = w.counts()
		assert.Equal(t, 1, alive)
		assert.True(t, b.opened())
		state := s.current()
		assert.Equal(t, StatusLeading, state.Status)
		assert.True(t, state.Healthy)

		b.turnOff()
		time.Sleep(pollInterval + time.Second)
		alive, _, _ = w.counts()
		assert.Zero(t, alive, "the child stops when the last tool is switched off")
		assert.Nil(t, w.holder, "the lock is given up")
		assert.False(t, b.opened(), "the listener is closed")
		assert.Equal(t, 1, b.ends, "the credential is revoked")
		assert.Equal(t, StatusIdle, s.current().Status)
	})
}

func TestLosingTheLockKillsTheChildBeforeAnotherStarts(t *testing.T) {
	for name, hang := range map[string]bool{"the connection fails": false, "the connection goes silent": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &world{}
				first, b1, stop1 := w.replica(t)
				defer stop1()
				b1.turnOn("a")
				time.Sleep(time.Minute)
				require.Equal(t, StatusLeading, first.current().Status)

				second, b2, stop2 := w.replica(t)
				defer stop2()
				b2.turnOn("a")
				time.Sleep(time.Minute)
				require.Equal(t, StatusWaiting, second.current().Status)
				require.False(t, b2.opened(), "a replica that waits listens on nothing")

				// Whoever takes the lock next, there is never a second child.
				lost := time.Now()
				w.lose(hang)
				time.Sleep(2 * time.Minute)
				w.mu.Lock()
				defer w.mu.Unlock()
				require.Len(t, w.kills, 1)
				assert.LessOrEqual(t, w.kills[0].Sub(lost), 5*time.Second)
				require.Len(t, w.starts, 2)
				assert.GreaterOrEqual(t, w.starts[1].Sub(lost), takeoverWait)
				assert.Equal(t, 1, w.maxAlive)
				assert.Equal(t, 1, w.alive)
			})
		})
	}
}

func TestAReplicaThatIsNotSureOfTheLockRoutesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(time.Minute)
		require.NoError(t, s.mayRoute())

		// As after a machine was suspended: the last check is long ago and the next has not run yet.
		s.mu.Lock()
		s.held.ok = s.held.ok.Add(-leaseFresh)
		s.mu.Unlock()
		require.Error(t, s.mayRoute())
		time.Sleep(checkInterval + time.Millisecond)
		_, _, kills := w.counts()
		assert.Equal(t, 1, kills, "a check that succeeds after too long a gap still counts as losing the lock")
	})
}

func TestCrashesBackOffAndRecover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{behave: func(c *fakeChild) { c.end() }}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(10 * time.Minute)
		_, starts, _ := w.counts()
		assert.InDelta(t, 14, starts, 3, "1, 2, 4 ... seconds apart, then a minute")
		assert.False(t, s.current().Healthy)
		assert.Equal(t, starts, s.current().Restarts)

		w.mu.Lock()
		w.behave = nil
		w.mu.Unlock()
		time.Sleep(2 * time.Minute)
		assert.True(t, s.current().Healthy)
	})
}

func TestAnInvalidPolicyIsNotRetriedUntilSomethingChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{behave: func(c *fakeChild) {
			c.report(report{Event: reportPolicyInvalid, Message: "line 3 is wrong"})
			c.end()
		}}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("bad")
		time.Sleep(time.Hour)
		_, starts, _ := w.counts()
		assert.Equal(t, 1, starts)
		assert.Equal(t, StatusPolicyInvalid, s.current().Status)
		assert.Equal(t, "line 3 is wrong", s.current().Message)

		w.mu.Lock()
		w.behave = nil
		w.mu.Unlock()
		b.turnOn("fixed")
		time.Sleep(pollInterval + time.Second)
		assert.Equal(t, StatusLeading, s.current().Status)
		assert.True(t, s.current().Healthy)
	})
}

func TestAChangeRestartsOnceThingsSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		_, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(time.Minute)
		b.turnOn("b")
		time.Sleep(pollInterval)
		b.turnOn("c")
		time.Sleep(time.Minute)
		alive, starts, kills := w.counts()
		assert.Equal(t, 1, alive)
		assert.LessOrEqual(t, starts, 3)
		assert.Zero(t, kills, "a restart lets a running tool finish")
		assert.Equal(t, starts-1, w.stops)
		assert.Equal(t, 1, w.maxAlive)
	})
}

// A tool that is still running holds the new child up, and a call to what was just switched on waits for that child.
func TestAChildThatFinishesBeforeItIsReplacedCountsAsStarting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{onStop: func() { time.Sleep(30 * time.Second) }}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(time.Minute)
		b.turnOn("b")
		time.Sleep(pollInterval + changeLimit + time.Second)
		_, starts, _ := w.counts()
		require.Equal(t, 1, starts, "the first child still runs a tool")
		require.False(t, s.current().Healthy)
		assert.True(t, s.current().starting("b", time.Now()))
	})
}

func TestAChildThatStaysDisconnectedIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{behave: func(c *fakeChild) {
			c.report(report{Event: reportConnected})
			time.Sleep(time.Minute)
			c.report(report{Event: reportDisconnected})
		}}
		_, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(5 * time.Minute)
		_, starts, _ := w.counts()
		assert.Equal(t, 2, starts)
	})
}

func TestStatesThatNeedSomeone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		b := &fakeBackend{}
		b.turnOn("a")
		s := newSupervisor(b, &fakeLocker{w: w, err: errPooler}, w.start)
		s.step(context.Background())
		assert.Equal(t, StatusPooler, s.current().Status)
		assert.Contains(t, s.current().Message, "database.direct_host")

		b.w.noKey = true
		s.step(context.Background())
		assert.Equal(t, StatusNeedsEncryptionKey, s.current().Status)
		_, starts, _ := w.counts()
		assert.Zero(t, starts)

		b.w.noKey = false
		s.locker = &fakeLocker{w: w, err: errors.New("dial db.internal as user marmot")}
		s.step(context.Background())
		assert.Equal(t, StatusWaiting, s.current().Status)
		assert.NotContains(t, s.current().Message, "db.internal", "what the database says is for the log")
	})
	assert.Equal(t, StatusDisabled, New(Options{}).State().Status)
}

func TestConstantChangesDoNotHoldOffARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		_, b, stop := w.replica(t)
		defer stop()
		b.turnOn("old")
		time.Sleep(time.Minute)

		// A deny is in force from here, while somebody edits a pipeline of their own once a second.
		changed := time.Now()
		for i := range 60 {
			b.turnOn(fmt.Sprint("deny+", i))
			time.Sleep(time.Second)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		require.Greater(t, len(w.starts), 1, "the old rules are still in force")
		assert.LessOrEqual(t, w.starts[1].Sub(changed), 10*time.Second)
	})
}

func TestALongLineDoesNotSilenceTheOnesAfterIt(t *testing.T) {
	long := strings.Repeat("x", maxReportLine+10)
	var got []report
	readReports(strings.NewReader(`{"event":"problem","message":"`+long+"\"}\n"+`{"event":"audit","head":"h","lines":9}`+"\n"), func(r report) { got = append(got, r) })
	require.Len(t, got, 1)
	assert.EqualValues(t, 9, got[0].Lines)

	var out bytes.Buffer
	newReporter(&out).send(report{Event: reportProblem, Message: long})
	assert.Less(t, out.Len(), maxReportLine, "the child never writes such a line itself")

	logs := &bytes.Buffer{}
	before := log.Logger
	log.Logger = zerolog.New(logs)
	t.Cleanup(func() { log.Logger = before })
	redact := func(s string) string { return strings.ReplaceAll(s, "hunter2", "[redacted]") }
	relayLogs(strings.NewReader(long+"\n"+`{"level":"error","message":"still heard hunter2","error":"hunter2","nested":{"a":["hunter2"]}}`+"\npanic: hunter2\n"), redact)
	assert.Contains(t, logs.String(), "still heard [redacted]")
	assert.NotContains(t, logs.String(), "hunter2")
}

func TestWhichStatesAreStarting(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		state State
		want  bool
	}{
		"it has not looked yet":                    {State{Status: StatusIdle}, true},
		"it took the lock":                         {State{Status: StatusLeading, Message: "starting"}, true},
		"it reads its audit log first":             {State{Status: StatusLeading, Message: "starting; it reads its audit log first, and no tool runs until that is done"}, true},
		"it lost its connection":                   {State{Status: StatusLeading, Message: "reconnecting"}, true},
		"it is up and has yet to say what it runs": {State{Status: StatusLeading, Healthy: true}, true},
		"the lock is held for now":                 {State{Status: StatusWaiting, Since: now.Add(-10 * time.Second)}, true},
		"the lock is held for good":                {State{Status: StatusWaiting, Since: now.Add(-time.Hour)}, false},
		"the lock could not be asked for":          {State{Status: StatusWaiting, Message: "could not ask the database for the lock", Since: now}, false},
		"it ended":                                 {State{Status: StatusLeading, Message: "it ended unexpectedly"}, false},
		"switched off":                             {State{Status: StatusDisabled}, false},
		"no encryption key":                        {State{Status: StatusNeedsEncryptionKey}, false},
		"a mistake in the policy":                  {State{Status: StatusPolicyInvalid}, false},
		"a pooler":                                 {State{Status: StatusPooler}, false},
		"the pipeline cannot be served":            {State{Status: StatusLeading, Message: "starting", Problems: []Problem{{Pipeline: "shop"}}}, false},
		"another pipeline cannot be served":        {State{Status: StatusLeading, Message: "starting", Problems: []Problem{{Pipeline: "other"}}}, true},
	} {
		assert.Equal(t, c.want, c.state.starting("shop", now), name)
	}
}

func (b *fakeBackend) hold(held bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.w.held = held
}

func TestAStopKeepsTheChildDownUntilResumed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(time.Minute)
		require.True(t, s.current().Healthy)

		b.hold(true)
		time.Sleep(pollInterval + time.Second)
		alive, starts, kills := w.counts()
		assert.Zero(t, alive)
		assert.Zero(t, kills, "it is asked first")
		assert.Equal(t, StatusStopped, s.current().Status)
		assert.False(t, s.current().Healthy)
		assert.False(t, s.current().starting("p", time.Now()))

		// Neither time nor a change starts it.
		b.turnOn("b")
		b.hold(true)
		time.Sleep(time.Hour)
		alive, again, _ := w.counts()
		assert.Zero(t, alive)
		assert.Equal(t, starts, again)

		b.hold(false)
		time.Sleep(pollInterval + time.Second)
		assert.True(t, s.current().Healthy, "it kept the lock, so it need not wait for it")
		assert.Equal(t, 1, w.maxAlive)
	})
}

// A stop that comes while a child is being replaced must not have a new one started from what was read before it.
func TestAStopDuringAReplacementStartsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{onStop: func() { time.Sleep(time.Minute) }}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(time.Minute)
		b.turnOn("b")
		time.Sleep(30 * time.Second)
		b.hold(true)
		time.Sleep(5 * time.Minute)
		alive, starts, _ := w.counts()
		assert.Zero(t, alive)
		assert.Equal(t, 1, starts)
		assert.Equal(t, StatusStopped, s.current().Status)
	})
}

func TestAWatchThatCannotStartIsKnownUntilItWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		full := report{Event: reportWatch, Pipeline: "a", Trigger: "unhealthy", Message: "too many"}
		w := &world{behave: func(c *fakeChild) {
			c.report(report{Event: reportConnected})
			c.report(full)
			c.report(full)
			c.report(report{Event: reportWatch, Pipeline: "a", Trigger: "other"})
			time.Sleep(time.Minute)
			c.report(report{Event: reportWatch, Pipeline: "a", Trigger: "unhealthy"})
		}}
		s, b, stop := w.replica(t)
		defer stop()
		b.turnOn("a")
		time.Sleep(30 * time.Second)
		state := s.current()
		assert.Equal(t, []WatchProblem{{Pipeline: "a", Trigger: "unhealthy", Message: "too many"}}, state.Watches)
		assert.Empty(t, state.Problems, "its tools are served all the same")
		time.Sleep(time.Minute)
		assert.Empty(t, s.current().Watches)
	})
}

// breaksOnce panics at the first look.
type breaksOnce struct {
	*fakeBackend
	looks atomic.Int32
}

func (b *breaksOnce) want(ctx context.Context) (*wanted, error) {
	if b.looks.Add(1) == 1 {
		panic("want")
	}
	return b.fakeBackend.want(ctx)
}

func TestALookThatPanicsIsFollowedByTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		b := &breaksOnce{fakeBackend: &fakeBackend{}}
		b.turnOn("a")
		s := newSupervisor(b, &fakeLocker{w: w}, w.start)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); s.run(ctx) }()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		_, starts, _ := w.counts()
		assert.Zero(t, starts)
		assert.EqualValues(t, 1, b.looks.Load(), "not again at once")
		time.Sleep(time.Minute)
		_, starts, _ = w.counts()
		assert.Equal(t, 1, starts)
	})
}
