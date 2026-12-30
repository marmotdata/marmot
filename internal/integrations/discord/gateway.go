package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Gateway opcodes.
const (
	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatAck   = 11
)

// intents are what the bot asks to be told: servers and their channels, messages in servers and direct messages. None is privileged. Without the privileged one for message content, Discord leaves out the text of a server's messages unless they mention the bot.
const intents = 1<<0 | 1<<9 | 1<<12

const (
	// quickReconnects is how many times in a row Listen reconnects by itself before it hands back to its caller, which waits longer.
	quickReconnects = 5
	helloTimeout    = 20 * time.Second
	// spareSessions is how many new sessions are left alone. Discord allows 1,000 a day and resets the token of a bot that goes over.
	spareSessions = 50
	// queued is how many events wait for the handler before reading stops.
	queued = 1000
)

// Codes the connection is closed with. Discord ends the session at 1000 and keeps it for resuming at any other.
const (
	closeDone   = 1000
	closeResume = 4000
)

// errResume says that a new connection may do better.
var errResume = errors.New("the connection to Discord ended")

// fatalCodes are the close codes Discord says not to reconnect after: the token, the shard, the version or the intents were refused.
var fatalCodes = map[int]bool{4004: true, 4010: true, 4011: true, 4012: true, 4013: true, 4014: true}

// session is what resuming needs. seq is read by the heartbeat too.
type session struct {
	id        string
	resumeURL string
	seq       atomic.Pointer[int64]
}

func (s *session) resumable() bool { return s.id != "" && s.resumeURL != "" && s.seq.Load() != nil }

func (s *session) reset() {
	s.id, s.resumeURL = "", ""
	s.seq.Store(nil)
}

type payload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// listener is one call of Listen. What it knows of servers belongs to the goroutine that reads the connection.
type listener struct {
	c     *Client
	creds *chat.Credentials
	h     chat.Handler
	cur   chat.Cursor
	sess  session
	botID string

	guilds     map[string]*guildState
	registered bool
	// awaited are the servers a new session has yet to tell about, each of which is then caught up with.
	awaited map[string]bool

	// queue holds what the handler takes in order. It outlives a connection, so nothing that was read is lost when one ends.
	queue chan func(context.Context)
	// parents is the queue's own, for threads the connection did not tell about.
	parents map[string]string
	// since is where the session began to carry on from, newest the newest message taken in and at the one kept for the next session, which stays behind while behind, the number of places still to be caught up with, is not 0. All are the queue's own.
	since, newest, at int64
	behind            int
	wg                sync.WaitGroup
}

// Listen implements chat.Platform. Discord resumes a session by itself, and cur keeps the last message taken in for when it does not.
func (c *Client) Listen(ctx context.Context, creds *chat.Credentials, cur chat.Cursor, h chat.Handler) error {
	if !tokenPattern.MatchString(creds.BotToken) {
		return errToken
	}
	l := &listener{c: c, creds: creds, h: h, cur: cur, botID: creds.BotUserID, guilds: map[string]*guildState{}, queue: make(chan func(context.Context), queued), parents: map[string]string{}}
	workCtx, stop := context.WithCancel(ctx)
	// A button that was acknowledged is seen through, so this waits for it. Queued messages are not.
	defer func() {
		stop()
		l.wg.Wait()
		if n := len(l.queue); n > 0 {
			log.Warn().Int("events", n).Msg("Listening to Discord ended before everything that arrived was handled")
		}
	}()
	l.wg.Go(func() {
		for {
			select {
			case <-workCtx.Done():
				return
			case f := <-l.queue:
				func() {
					defer fault.Caught(nil, "Taking in a Discord event failed")
					f(workCtx)
				}()
			}
		}
	})
	for tries := 0; ; tries++ {
		began := time.Now()
		err := l.connect(ctx)
		h.Connected(false)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(began) >= c.steady {
			tries = 0
		}
		if !errors.Is(err, errResume) || tries >= quickReconnects {
			return err
		}
		wait := time.Duration(tries)*time.Second + rand.N(time.Second) //nolint:gosec // G404: jitter, not a secret
		if !l.sess.resumable() {
			// A new session costs one of the day's, and Discord allows one every five seconds.
			wait += 5 * time.Second
		}
		if c.sleep(ctx, wait) != nil {
			return nil
		}
	}
}

// address is where to open the connection: the session's own address, or the one Discord gives for a new session while the day still has some left.
func (l *listener) address(ctx context.Context) (string, error) {
	base := l.sess.resumeURL
	if !l.sess.resumable() {
		var g struct {
			URL   string `json:"url"`
			Limit struct {
				Total      int   `json:"total"`
				Remaining  int   `json:"remaining"`
				ResetAfter int64 `json:"reset_after"`
			} `json:"session_start_limit"`
		}
		if err := l.c.call(ctx, http.MethodGet, "/gateway/bot", l.creds.BotToken, nil, &g); err != nil {
			if errors.Is(err, chat.ErrFatal) {
				return "", err
			}
			return "", fmt.Errorf("%w: %w", errResume, err)
		}
		if g.Limit.Total > spareSessions && g.Limit.Remaining < spareSessions {
			return "", fmt.Errorf("%w: the bot has started almost as many sessions as Discord allows in a day, and can start more in %s", chat.ErrFatal, (time.Duration(g.Limit.ResetAfter) * time.Millisecond).Round(time.Minute))
		}
		base = g.URL
	}
	// The token goes to this address, so it is encrypted wherever the API is.
	if !strings.HasPrefix(base, "wss://") && (strings.HasPrefix(l.c.API, "https://") || !strings.HasPrefix(base, "ws://")) {
		l.sess.reset()
		return "", fmt.Errorf("%w: discord gave no address to connect to", errResume)
	}
	return strings.TrimRight(base, "/") + "/?v=10&encoding=json", nil
}

// connect runs one connection. It returns errResume when another may do better, and anything else when it would not.
func (l *listener) connect(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	url, err := l.address(ctx)
	if err != nil {
		return err
	}
	conn, err := l.c.Dial(ctx, url)
	if err != nil {
		return fmt.Errorf("%w: %w", errResume, err)
	}
	var once sync.Once
	closeConn := func(code int) { once.Do(func() { _ = conn.Close(code) }) } // the socket is going either way
	defer closeConn(closeResume)
	// Unguarded: it only closes the connection
	go func() {
		<-ctx.Done()
		closeConn(closeDone) // only when the caller ends listening: otherwise it is closed by now
	}()

	interval, err := readHello(conn)
	if err != nil {
		return err
	}
	w := &writer{conn: conn}
	acked := &atomic.Bool{}
	acked.Store(true)
	go l.heartbeat(ctx, w, interval, acked, func() { closeConn(closeResume) })

	if l.sess.resumable() {
		err = w.send(opResume, map[string]any{"token": l.creds.BotToken, "session_id": l.sess.id, "seq": *l.sess.seq.Load()})
	} else {
		err = w.send(opIdentify, map[string]any{
			"token":      l.creds.BotToken,
			"intents":    intents,
			"properties": map[string]string{"os": "linux", "browser": "marmot", "device": "marmot"},
		})
	}
	if err != nil {
		return fmt.Errorf("%w while signing in", errResume)
	}

	for {
		data, err := conn.Read()
		if err != nil {
			var ce *chat.CloseError
			if errors.As(err, &ce) {
				if fatalCodes[ce.Code] {
					return fmt.Errorf("%w: discord closed the connection with code %d", chat.ErrFatal, ce.Code)
				}
				switch ce.Code {
				case 4003, 4007, 4009:
					l.sess.reset()
				}
				return fmt.Errorf("%w with code %d", errResume, ce.Code)
			}
			return errResume
		}
		var p payload
		if json.Unmarshal(data, &p) != nil {
			continue
		}
		switch p.Op {
		case opDispatch:
			if err := l.dispatch(ctx, p); err != nil {
				return err
			}
			if p.S != nil {
				l.sess.seq.Store(p.S)
			}
		case opHeartbeat:
			if w.send(opHeartbeat, l.sess.seq.Load()) != nil {
				return errResume
			}
		case opHeartbeatAck:
			acked.Store(true)
		case opReconnect:
			return errResume
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(p.D, &resumable) // absent means that it is not
			if !resumable {
				l.sess.reset()
			}
			return errResume
		}
	}
}

func readHello(conn chat.Conn) (time.Duration, error) {
	got := make(chan time.Duration, 1)
	go func() {
		defer fault.Caught(nil, "Reading Discord's hello failed", func() { got <- 0 })
		var p payload
		var hello struct {
			HeartbeatInterval int64 `json:"heartbeat_interval"`
		}
		data, err := conn.Read()
		if err != nil || json.Unmarshal(data, &p) != nil || p.Op != opHello || json.Unmarshal(p.D, &hello) != nil {
			got <- 0
			return
		}
		got <- time.Duration(hello.HeartbeatInterval) * time.Millisecond
	}()
	t := time.NewTimer(helloTimeout)
	defer t.Stop()
	select {
	case d := <-got:
		if d > 0 {
			return d, nil
		}
	case <-t.C:
	}
	return 0, fmt.Errorf("%w before discord said hello", errResume)
}

// heartbeat keeps the connection alive. A heartbeat Discord did not acknowledge before the next is due means that the connection is dead, and it is closed so that the session resumes on another.
func (l *listener) heartbeat(ctx context.Context, w *writer, interval time.Duration, acked *atomic.Bool, dead func()) {
	defer fault.Caught(nil, "Keeping the connection to Discord alive failed", dead)
	timer := time.NewTimer(rand.N(interval)) //nolint:gosec // G404: jitter, not a secret
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if !acked.Swap(false) {
			log.Warn().Msg("Discord stopped answering heartbeats; reconnecting")
			dead()
			return
		}
		if w.send(opHeartbeat, l.sess.seq.Load()) != nil {
			dead()
			return
		}
		timer.Reset(interval)
	}
}

type writer struct {
	conn chat.Conn
	mu   sync.Mutex
}

func (w *writer) send(op int, d any) error {
	data, err := json.Marshal(map[string]any{"op": op, "d": d})
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.Write(data)
}

// beside runs f beside the queue.
func (l *listener) beside(f func()) {
	l.wg.Go(func() {
		defer fault.Caught(nil, "Answering on Discord failed")
		f()
	})
}

// later hands work to the queue. Reading waits while the queue is full, and Discord then keeps what is to come.
func (l *listener) later(ctx context.Context, f func(context.Context)) error {
	select {
	case l.queue <- f:
		return nil
	case <-ctx.Done():
		return errResume
	}
}

// dispatch takes one event. It fails only when the connection is ending, and the event is then not counted as read.
func (l *listener) dispatch(ctx context.Context, p payload) error {
	switch p.T {
	case "READY":
		var r struct {
			SessionID string `json:"session_id"`
			ResumeURL string `json:"resume_gateway_url"`
			User      user   `json:"user"`
			App       struct {
				ID string `json:"id"`
			} `json:"application"`
			Guilds []struct {
				ID string `json:"id"`
			} `json:"guilds"`
		}
		if json.Unmarshal(p.D, &r) != nil {
			return nil
		}
		l.sess.id, l.sess.resumeURL = r.SessionID, r.ResumeURL
		if r.User.ID != "" {
			l.botID = r.User.ID
		}
		l.h.Connected(true)
		log.Info().Msg("Discord bot connected")
		if !l.registered && snowflakePattern.MatchString(r.App.ID) {
			l.registered = true
			l.beside(func() { l.register(r.App.ID) })
		}
		l.awaited = map[string]bool{}
		for _, g := range r.Guilds {
			l.awaited[g.ID] = true
		}
		servers := len(l.awaited)
		return l.later(ctx, func(ctx context.Context) { l.newSession(ctx, servers) })
	case "RESUMED":
		l.h.Connected(true)
	case "MESSAGE_CREATE":
		return l.message(ctx, p.D)
	case "INTERACTION_CREATE":
		return l.interaction(ctx, p.D)
	default:
		return l.server(ctx, p)
	}
	return nil
}

// register sets the bot's one command, /marmot. It replaces what was there, so doing it again changes nothing.
func (l *listener) register(appID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sub := func(name, description string, options ...any) map[string]any {
		return map[string]any{"type": 1, "name": name, "description": description, "options": append([]any{}, options...)}
	}
	code := map[string]any{"type": 3, "name": "code", "description": "The code Marmot shows under Account, Chat accounts", "required": true, "min_length": 8, "max_length": 12}
	commands := []any{map[string]any{
		"name": "marmot", "type": 1, "description": "Ask Marmot about your data",
		"integration_types": []int{0},    // added to a server
		"contexts":          []int{0, 1}, // used in a server, or in a direct message with the bot
		"options": []any{
			sub(chat.CommandLink, "Link this account to your Marmot user", code),
			sub(chat.CommandUnlink, "Stop linking this account to Marmot"),
			sub(chat.CommandNew, "Start a new conversation"),
			sub(chat.CommandHelp, "Show what Marmot can do here"),
		},
	}}
	err := chat.Retry(ctx, 20*time.Second, func(ctx context.Context) error {
		return l.c.call(ctx, http.MethodPut, "/applications/"+appID+"/commands", l.creds.BotToken, commands, nil)
	})
	if err != nil {
		log.Warn().Err(err).Msg("Setting up the Discord /marmot command failed")
	}
}
