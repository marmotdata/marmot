package chatops

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// syncEvery is how often each replica has the configuration's bots take their place, and reconcileEvery how often the listening one looks for bots added, changed or removed that it was not told of.
	syncEvery      = time.Minute
	reconcileEvery = 15 * time.Second
	sweepEvery     = time.Hour
	backoffMin     = time.Second
	backoffMax     = 5 * time.Minute
	// fatalBackoff is the wait after a platform refused the credentials: trying sooner only gets the bot limited or banned.
	fatalBackoff = 15 * time.Minute
	// syncWait is how long a replica that starts waits to know the configuration's bots before it listens without them, since the platform of one may be out of reach.
	syncWait = 15 * time.Second
	// watchRetry is how long after losing the connection it is told of changes on the listening replica opens another.
	watchRetry = 5 * time.Second
	// dbTimeout bounds a write made as things close.
	dbTimeout = 5 * time.Second
)

// supervisor runs one listener for each listen key, on whichever replica holds the lease.
type supervisor struct {
	svc *Service
	// How often it does things, shorter in tests.
	try, extend, tick, reconcileEvery, noticesEvery, syncWait, watchRetry time.Duration

	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	connected map[string][]string // listen key to its connections, while connected
	changed   chan struct{}
}

func newSupervisor(svc *Service) *supervisor {
	return &supervisor{svc: svc, try: leaseTry, extend: leaseExtend, tick: time.Second, reconcileEvery: reconcileEvery, noticesEvery: noticesEvery, syncWait: syncWait, watchRetry: watchRetry, connected: map[string][]string{}, changed: make(chan struct{}, 1)}
}

func (sv *supervisor) start(ctx context.Context) {
	ctx, sv.cancel = context.WithCancel(ctx)
	synced := make(chan struct{})
	// Unguarded: sync ends the panics of what it calls, and tried only closes a channel
	sv.wg.Go(func() { sv.sync(ctx, sync.OnceFunc(func() { close(synced) })) })
	// Unguarded: taking and giving up the lease end their own panics, as do the goroutines that hold starts
	sv.wg.Go(func() {
		// Taking over with no tokens yet for the configuration's bots would give up their half written answers and leave them unheard until the next look
		wait := time.NewTimer(sv.syncWait)
		defer wait.Stop()
		select {
		case <-synced:
		case <-wait.C:
		case <-ctx.Done():
		}
		for ctx.Err() == nil {
			until, ok, err := sv.svc.lease.take(ctx, nil)
			if err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("Taking the lease to listen to chat failed")
			}
			if ok {
				sv.hold(ctx, until)
			}
			_ = chat.Sleep(ctx, sv.try/2+rand.N(sv.try/2+1)) //nolint:gosec // G404: jitter, not a secret
		}
	})
}

// stop closes every listener, gives up the lease and waits for both.
func (sv *supervisor) stop() {
	if sv.cancel != nil {
		sv.cancel()
	}
	sv.wg.Wait()
}

// sync runs on every replica, since each has the tokens of the configuration's bots only in its own memory. tried is called once it knows those the database knows and has asked about the others, however that went.
func (sv *supervisor) sync(ctx context.Context, tried func()) {
	defer tried()
	src, ok := sv.svc.conns.(syncer)
	if !ok {
		return
	}
	for ctx.Err() == nil {
		err := fault.Try(nil, "Reading which chat bots of the configuration are known failed", func() error { return src.Recognise(ctx) })
		if err == nil {
			break
		}
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("Reading which chat bots of the configuration are known failed, and is tried again in a moment")
		}
		_ = chat.Sleep(ctx, backoffMin)
	}
	said := ""
	for ctx.Err() == nil {
		err := fault.Try(nil, "Setting up chat bots from the configuration failed", func() error { return src.Sync(ctx) })
		tried()
		switch {
		case err == nil:
			said = ""
		case ctx.Err() == nil && err.Error() != said:
			said = err.Error()
			log.Warn().Err(err).Msg("Setting up chat bots from the configuration failed, and is tried again every minute")
		}
		_ = chat.Sleep(ctx, syncEvery)
	}
}

// hold listens for as long as the lease can be extended, and returns once nothing listens any more.
func (sv *supervisor) hold(ctx context.Context, until held) {
	lctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		stop()
		wg.Wait()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbTimeout)
		defer cancel()
		if err := fault.Try(nil, "Giving up the lease to listen to chat failed", func() error { return sv.svc.lease.giveUp(cctx) }); err != nil {
			log.Warn().Err(err).Msg("Giving up the lease to listen to chat failed, so another replica waits until it lapses")
		}
	}()
	log.Info().Msg("This replica listens to chat")
	wg.Go(func() { sv.listen(lctx) })
	if sv.svc.agents != nil && sv.svc.changes != nil {
		// Unguarded: run ends the panics of each look
		wg.Go(func() { newNoticer(sv.svc).run(lctx, sv.noticesEvery) })
	}

	next := time.Now().Add(sv.extend)
	ticker := time.NewTicker(sv.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sv.changed:
			next = time.Now()
		case <-ticker.C:
		}
		now := time.Now()
		if until.lapsed(now) {
			log.Warn().Msg("The lease to listen to chat could not be extended, so this replica stops listening")
			return
		}
		if now.Before(next) {
			continue
		}
		next = now.Add(sv.extend)
		// Never waited for past the moment the lease must be given up
		tctx, cancel := context.WithDeadline(ctx, until.until)
		extended, ok, err := sv.svc.lease.take(tctx, sv.listening())
		cancel()
		switch {
		case err != nil:
			if ctx.Err() == nil {
				log.Warn().Err(err).Msg("Extending the lease to listen to chat failed")
			}
			next = now.Add(sv.tick)
		case !ok:
			log.Warn().Msg("Another replica listens to chat now, so this one stops")
			return
		default:
			until = extended
		}
	}
}

// listening are the connections heard now by this replica.
func (sv *supervisor) listening() []string {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	out := []string{}
	for _, ids := range sv.connected {
		out = append(out, ids...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (sv *supervisor) setConnected(key string, connections []string, on bool) {
	sv.mu.Lock()
	if on {
		sv.connected[key] = connections
	} else {
		delete(sv.connected, key)
	}
	sv.mu.Unlock()
	select {
	case sv.changed <- struct{}{}:
	default:
	}
}

// wanted is a listener that ought to run.
type wanted struct {
	creds       *chat.Credentials
	connections []string
	// version changes with the tokens or the connections, and then the listener starts anew.
	version string
	// changedAt is when somebody last changed one of the connections, which has a listener that waits to try again do so now.
	changedAt time.Time
}

// unread are the providers and connections that could not be read. What listens to them is left alone, since a database that does not answer is no reason to hang up.
type unread struct{ providers, connections map[string]bool }

func (u unread) touches(w wanted) bool {
	return u.providers[w.creds.Provider] || slices.ContainsFunc(w.connections, func(id string) bool { return u.connections[id] })
}

type running struct {
	wanted
	cancel context.CancelFunc
	done   chan struct{}
	// waiting is set between two tries.
	waiting atomic.Bool
}

func (r *running) stop() {
	r.cancel()
	<-r.done
}

// listen keeps a listener going for every listen key the connections need, until ctx ends and all of them have stopped.
func (sv *supervisor) listen(ctx context.Context) {
	active := map[string]*running{}
	look := make(chan struct{}, 1)
	var watching sync.WaitGroup
	defer watching.Wait()
	if src, ok := sv.svc.conns.(watcher); ok {
		watching.Go(func() { sv.watch(ctx, src, look) })
	}
	defer func() {
		for _, r := range active {
			r.cancel()
		}
		for _, r := range active {
			<-r.done
		}
	}()
	if sv.svc.talk != nil {
		_ = fault.Try(nil, "Closing the answers in chat that another replica left failed", func() error { sv.svc.talk.TookOver(ctx); return nil })
	}
	var swept time.Time
	said := map[string]string{}
	for ctx.Err() == nil {
		func() {
			defer fault.Caught(nil, "Looking for the chat bots to listen to failed")
			want, skipped := sv.wanted(ctx, said)
			sv.reconcile(ctx, active, want, skipped)
		}()
		if time.Since(swept) >= sweepEvery {
			swept = time.Now()
			if err := fault.Try(nil, "Clearing old chat records failed", func() error { return sv.svc.sweep(ctx) }); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("Clearing old chat records failed")
			}
		}
		next := time.NewTimer(sv.reconcileEvery)
		select {
		case <-ctx.Done():
		case <-look:
		case <-next.C:
		}
		next.Stop()
	}
}

// watch asks for a look whenever a bot was changed. Changes while a look is under way are one more look.
func (sv *supervisor) watch(ctx context.Context, src watcher, look chan<- struct{}) {
	said := false
	for ctx.Err() == nil {
		err := fault.Try(nil, "Hearing of changed chat bots failed", func() error {
			return src.Watch(ctx, func() {
				said = false
				select {
				case look <- struct{}{}:
				default:
				}
			})
		})
		if ctx.Err() != nil {
			return
		}
		if !said {
			said = true
			log.Warn().Err(err).Msg("Chat is not told of changed bots at once until this works again")
		}
		_ = chat.Sleep(ctx, sv.watchRetry/2+rand.N(sv.watchRetry/2+1)) //nolint:gosec // G404: jitter, not a secret
	}
}

// reconcile stops what is no longer wanted before it starts anything, so that a bot whose token changed is never listened to twice.
func (sv *supervisor) reconcile(ctx context.Context, active map[string]*running, want map[string]wanted, skipped unread) {
	for key, r := range active {
		w, ok := want[key]
		again := r.waiting.Load() && w.changedAt.After(r.changedAt)
		if (ok && w.version == r.version && !again) || skipped.touches(r.wanted) {
			continue
		}
		r.stop()
		delete(active, key)
	}
	for key, w := range want {
		if _, ok := active[key]; ok || ctx.Err() != nil {
			continue
		}
		lctx, cancel := context.WithCancel(ctx)
		r := &running{wanted: w, cancel: cancel, done: make(chan struct{})}
		active[key] = r
		go func() {
			defer close(r.done)
			for wait := backoffMin; lctx.Err() == nil; wait = min(wait*2, backoffMax) {
				_ = fault.Try(fault.About{"provider": w.creds.Provider, "connection_ids": w.connections, "retry_in": wait.String()}, "Listening to chat broke and starts again after a pause", func() error { sv.keepListening(lctx, key, w, &r.waiting); return nil })
				_ = chat.Sleep(lctx, wait)
			}
		}()
	}
}

// wanted returns the listeners there ought to be, and what could not be read. said holds the last complaint about each, so that one that stays broken is logged once.
func (sv *supervisor) wanted(ctx context.Context, said map[string]string) (map[string]wanted, unread) {
	want, skipped := map[string]wanted{}, unread{providers: map[string]bool{}, connections: map[string]bool{}}
	complain := func(about string, err error) {
		if ctx.Err() == nil && said[about] != err.Error() {
			said[about] = err.Error()
			log.Warn().Err(err).Str("about", about).Msg("Reading chat connections failed")
		}
	}
	for _, provider := range sv.svc.platforms.providers() {
		ws, err := sv.svc.conns.ChatWorkspaces(ctx, provider)
		if err != nil {
			skipped.providers[provider] = true
			complain(provider, err)
			continue
		}
		delete(said, provider)
		for _, w := range ws {
			if !w.OK {
				continue
			}
			creds, err := sv.svc.conns.ChatCredentials(ctx, w.ConnectionID)
			if errors.Is(err, ErrConnection) {
				continue
			}
			if err != nil {
				skipped.connections[w.ConnectionID] = true
				complain(w.ConnectionID, err)
				continue
			}
			delete(said, w.ConnectionID)
			key := sv.svc.platforms[provider].ListenKey(creds)
			if key == "" {
				continue
			}
			cur, ok := want[key]
			if !ok {
				cur.creds = creds
			}
			cur.connections = append(cur.connections, w.ConnectionID)
			if w.ChangedAt.After(cur.changedAt) {
				cur.changedAt = w.ChangedAt
			}
			cur.version += w.ConnectionID + " " + tokens{bot: creds.BotToken, app: creds.AppToken}.key(provider) + "\n"
			want[key] = cur
		}
	}
	return want, skipped
}

// keepListening listens until ctx ends, waiting longer each time it fails.
func (sv *supervisor) keepListening(ctx context.Context, key string, w wanted, waiting *atomic.Bool) {
	p := sv.svc.platforms[w.creds.Provider]
	logged := log.With().Str("provider", w.creds.Provider).Str("connection_id", w.creds.ConnectionID).Logger()
	h := &handler{svc: sv.svc, provider: w.creds.Provider, connections: w.connections, onConnected: func(on bool) {
		if ctx.Err() != nil {
			on = false
		}
		sv.setConnected(key, w.connections, on)
		if on {
			sv.health(ctx, w, nil)
		}
	}}
	wait := backoffMin
	for ctx.Err() == nil {
		started := time.Now()
		err := fault.Try(fault.About{"provider": w.creds.Provider, "connection_ids": w.connections}, "Listening to chat failed", func() error { return p.Listen(ctx, w.creds, sv.svc.cursor(w.creds), h) })
		waiting.Store(true)
		sv.setConnected(key, nil, false)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("the platform closed the connection")
		}
		err = Clean(w.creds, err)
		sv.health(ctx, w, err)
		// A connection that stayed up a while earns a quick retry
		if time.Since(started) > 2*backoffMax {
			wait = backoffMin
		}
		if errors.Is(err, chat.ErrFatal) {
			wait = fatalBackoff
		}
		logged.Warn().Err(err).Dur("retry_in", wait).Msg("Chat listener disconnected")
		// Jitter keeps replicas and bots from reconnecting in step
		_ = chat.Sleep(ctx, wait/2+rand.N(wait/2+1)) //nolint:gosec // G404: jitter, not a secret
		waiting.Store(false)
		wait = min(wait*2, backoffMax)
	}
}

// health records for each of a listener's connections whether it works.
func (sv *supervisor) health(ctx context.Context, w wanted, err error) {
	r, ok := sv.svc.conns.(healthRecorder)
	if !ok {
		return
	}
	for _, id := range w.connections {
		creds := *w.creds
		creds.ConnectionID = id
		r.ChatHealth(ctx, &creds, err)
	}
}

func (s *Service) cursor(creds *chat.Credentials) chat.Cursor {
	if c, ok := s.conns.(cursors); ok {
		return c.ChatCursor(creds)
	}
	return &memoryCursor{}
}

// memoryCursor is for a source that keeps no cursor: a poll then takes in again what the platform still holds after a restart, which the record of what was seen sorts out.
type memoryCursor struct {
	mu sync.Mutex
	at int64
}

func (c *memoryCursor) Load(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at, nil
}

func (c *memoryCursor) Save(_ context.Context, at int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
	return nil
}

// sweep clears old records and those of connections that are gone.
func (s *Service) sweep(ctx context.Context) error {
	ids := []string{}
	for _, provider := range s.platforms.providers() {
		ws, err := s.conns.ChatWorkspaces(ctx, provider)
		if err != nil {
			ids = nil
			break
		}
		for _, w := range ws {
			ids = append(ids, w.ConnectionID)
		}
	}
	return s.store.sweep(ctx, ids, s.now())
}
