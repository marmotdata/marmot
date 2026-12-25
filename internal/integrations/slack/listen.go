package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// answerTimeout bounds what is done before a message or a command is acknowledged, for which Slack gives three seconds.
	answerTimeout = 2500 * time.Millisecond
	helloTimeout  = 20 * time.Second
	// drainTimeout is how long a connection Slack is about to close is still read while the next one opens. Slack warns some 10 seconds ahead.
	drainTimeout = 15 * time.Second
	// quickRefreshes is how many connections in a row may be asked to refresh within steadyAfter before Listen leaves the waiting to its caller.
	quickRefreshes = 10
	steadyAfter    = time.Minute
)

var (
	errRefresh = errors.New("slack asked for a new connection")
	errNoHello = errors.New("slack opened the connection but did not say hello")
)

// Listen implements chat.Platform. Slack closes each connection after some hours and says so shortly before. The next one is then opened while the first is still read, since Slack delivers to either, so that nothing is missed in between.
func (c *Client) Listen(ctx context.Context, creds *chat.Credentials, _ chat.Cursor, h chat.Handler) error {
	if creds.AppToken == "" {
		return fmt.Errorf("%w: there is no app-level token to listen with", chat.ErrFatal)
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	l := &listener{client: c, creds: creds, h: h, news: make(chan news)}
	var running sync.WaitGroup
	up := map[int]bool{}
	connected := false
	report := func() {
		if on := len(up) > 0; on != connected {
			connected = on
			h.Connected(on)
		}
	}
	defer func() {
		cancel()
		running.Wait()
		clear(up)
		report()
		// A decision that has begun is finished and shown, since the person was told nothing yet.
		l.presses.Wait()
	}()

	newest, quick := 0, 0
	var opened time.Time
	open := func() {
		newest++
		opened = time.Now()
		id := newest
		running.Go(func() {
			err := fault.Try(nil, "Listening to Slack failed", func() error { return l.socket(ctx, id) })
			l.tell(ctx, news{id: id, what: ended, err: err})
		})
	}
	open()
	for {
		select {
		case <-parent.Done():
			return nil
		case n := <-l.news:
			switch n.what {
			case ready:
				up[n.id] = true
			case refresh:
				if n.id != newest {
					break
				}
				if quick++; time.Since(opened) >= steadyAfter {
					quick = 0
				}
				if quick > quickRefreshes {
					return errRefresh
				}
				open()
			case ended:
				delete(up, n.id)
				if parent.Err() != nil {
					return nil
				}
				if n.id == newest || errors.Is(n.err, chat.ErrFatal) {
					return n.err
				}
			}
			report()
		}
	}
}

// What a connection tells Listen.
const (
	ready = iota
	refresh
	ended
)

type news struct {
	id   int
	what int
	err  error
}

type listener struct {
	client *Client
	creds  *chat.Credentials
	h      chat.Handler
	news   chan news
	// one lets a single message through at a time, for the moments when two connections are open.
	one sync.Mutex
	// presses are the decisions under way.
	presses sync.WaitGroup
}

func (l *listener) tell(ctx context.Context, n news) {
	select {
	case l.news <- n:
	case <-ctx.Done():
	}
}

// open asks Slack for a Socket Mode address. It carries a ticket, so it is never logged or put in an error.
func (c *Client) open(ctx context.Context, appToken string) (string, error) {
	var r struct {
		URL string `json:"url"`
	}
	if err := c.call(ctx, "apps.connections.open", appToken, map[string]any{}, &r); err != nil {
		return "", err
	}
	if !strings.HasPrefix(r.URL, "wss://") {
		return "", errors.New("slack returned no Socket Mode address")
	}
	return r.URL, nil
}

// envelope is one Socket Mode message.
type envelope struct {
	Type       string          `json:"type"`
	EnvelopeID string          `json:"envelope_id"`
	Payload    json.RawMessage `json:"payload"`
	Reason     string          `json:"reason"`
}

// socket opens one connection and reads it until it closes.
func (l *listener) socket(ctx context.Context, id int) error {
	address, err := l.client.open(ctx, l.creds.AppToken)
	if err != nil {
		return err
	}
	conn, err := l.client.Dial(ctx, address)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	closed := make(chan struct{})
	// Unguarded: it only closes the connection
	go func() {
		defer close(closed)
		<-ctx.Done()
		_ = conn.Close(1000) // closing is how a blocked read is ended
	}()
	defer func() {
		cancel(nil)
		<-closed
	}()
	hello := time.AfterFunc(helloTimeout, func() { cancel(errNoHello) })
	defer hello.Stop()

	asked := false
	for {
		data, err := conn.Read()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return context.Cause(ctx)
			case asked:
				return errRefresh
			}
			return fmt.Errorf("reading Socket Mode: %w", err)
		}
		var env envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case "hello":
			hello.Stop()
			l.tell(ctx, news{id: id, what: ready})
			log.Debug().Msg("Slack Socket Mode connected")
		case "disconnect":
			if env.Reason == "link_disabled" {
				return fmt.Errorf("%w: Socket Mode is turned off for the app", chat.ErrFatal)
			}
			if !asked {
				asked = true
				drain := time.AfterFunc(drainTimeout, func() { cancel(errRefresh) })
				defer drain.Stop()
				l.tell(ctx, news{id: id, what: refresh})
			}
		default:
			l.take(ctx, conn, env)
		}
	}
}

// take handles one envelope and acknowledges it. A message that could not be recorded is left unacknowledged, so that Slack delivers it again.
func (l *listener) take(ctx context.Context, conn chat.Conn, env envelope) {
	switch env.Type {
	case "slash_commands":
		var reply map[string]any
		_ = l.alone(func() error { reply = l.command(ctx, env.Payload); return nil })
		ack(conn, env.EnvelopeID, reply)
	case "interactive":
		// The press is acknowledged before it is acted on, since a decision may take longer than Slack waits.
		ack(conn, env.EnvelopeID, nil)
		l.presses.Go(func() {
			defer fault.Caught(nil, "Acting on a Slack button failed")
			l.press(context.WithoutCancel(ctx), env.Payload)
		})
	case "events_api":
		if err := l.alone(func() error { return l.event(ctx, env.Payload) }); err != nil {
			log.Warn().Err(err).Msg("A Slack message could not be recorded and is left for Slack to deliver again")
			return
		}
		ack(conn, env.EnvelopeID, nil)
	default:
		ack(conn, env.EnvelopeID, nil)
	}
}

// alone runs f while the bot takes in nothing else.
func (l *listener) alone(f func() error) error {
	l.one.Lock()
	defer l.one.Unlock()
	return fault.Try(nil, "Taking in a Slack event failed", f)
}

func ack(conn chat.Conn, id string, payload map[string]any) {
	if id == "" {
		return
	}
	msg := map[string]any{"envelope_id": id}
	if payload != nil {
		msg["payload"] = payload
	}
	data, err := json.Marshal(msg)
	if err == nil {
		err = conn.Write(data)
	}
	if err != nil {
		log.Warn().Err(err).Msg("Acknowledging a Slack event failed")
	}
}
