package chattest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Call is one request made of the fake Platform.
type Call struct {
	// Op is send, edit or delete.
	Op  string
	To  chat.Target
	Ref chat.Ref
	Out chat.Outgoing
	// At is when it began, and Err how it ended.
	At  time.Time
	Err error
}

// Platform is a whole chat platform in memory, for testing what stands on one. It refuses what Fit refuses, as a real platform does.
type Platform struct {
	Name  string
	Limit chat.Limits
	// Took is how long a request takes.
	Took time.Duration
	// Fail, when set, decides how a request ends before anything is changed. n counts the requests of that kind, from 1.
	Fail func(op string, n int) error
	// ListenFunc, when set, is what Listen does. Otherwise it reports the connection up and waits.
	ListenFunc func(ctx context.Context, creds *chat.Credentials, cur chat.Cursor, h chat.Handler) error
	// ChannelList is what Channels returns.
	ChannelList []chat.Channel

	mu     sync.Mutex
	busy   int
	most   int
	count  map[string]int
	calls  []Call
	next   int
	order  []chat.Ref
	screen map[chat.Ref]chat.Outgoing
}

var _ chat.Platform = (*Platform)(nil)

// NewPlatform returns a platform with 2,000 characters a message and an edit a second.
func NewPlatform() *Platform {
	return &Platform{
		Name:  "fake",
		Limit: chat.Limits{Text: 2000, Title: 200, Body: 2000, Fields: 10, FieldLabel: 100, FieldValue: 500, Card: 4000, Buttons: 5, ButtonLabel: 40, ButtonBytes: 64, EditInterval: time.Second, GroupEditInterval: 3 * time.Second},
		count: map[string]int{}, screen: map[chat.Ref]chat.Outgoing{},
	}
}

// Provider implements chat.Platform.
func (p *Platform) Provider() string { return p.Name }

// Limits implements chat.Platform.
func (p *Platform) Limits() chat.Limits { return p.Limit }

// Verify implements chat.Platform.
func (p *Platform) Verify(_ context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	if creds.BotToken == "" {
		return nil, chat.ErrFatal
	}
	return &chat.Bot{UserID: "bot", Username: "marmot", Name: "Marmot", WorkspaceID: "workspace", WorkspaceName: "Workspace"}, nil
}

// ListenKey implements chat.Platform.
func (p *Platform) ListenKey(creds *chat.Credentials) string {
	if creds.BotToken == "" {
		return ""
	}
	return chat.TokenKey(p.Name, creds.BotToken)
}

// Listen implements chat.Platform.
func (p *Platform) Listen(ctx context.Context, creds *chat.Credentials, cur chat.Cursor, h chat.Handler) error {
	if p.ListenFunc != nil {
		return p.ListenFunc(ctx, creds, cur, h)
	}
	h.Connected(true)
	<-ctx.Done()
	h.Connected(false)
	return nil
}

func (p *Platform) begin(ctx context.Context, op string) (time.Time, error) {
	p.mu.Lock()
	p.busy++
	p.most = max(p.most, p.busy)
	p.count[op]++
	n, at := p.count[op], time.Now()
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
	}()
	if p.Took > 0 {
		if err := chat.Sleep(ctx, p.Took); err != nil {
			return at, err
		}
	}
	if err := ctx.Err(); err != nil {
		return at, err
	}
	if p.Fail != nil {
		return at, p.Fail(op, n)
	}
	return at, nil
}

func (p *Platform) end(c Call) error {
	p.calls = append(p.calls, c)
	return c.Err
}

// Send implements chat.Platform.
func (p *Platform) Send(ctx context.Context, _ *chat.Credentials, to chat.Target, out chat.Outgoing) (chat.Ref, error) {
	at, err := p.begin(ctx, "send")
	if err == nil {
		err = chat.Fit(p.Limit, out)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := Call{Op: "send", To: to, Out: out, At: at, Err: err}
	if err == nil {
		p.next++
		c.Ref = chat.Ref{ChannelID: to.ChannelID, MessageID: strconv.Itoa(p.next)}
		p.order = append(p.order, c.Ref)
		p.screen[c.Ref] = out
	}
	return c.Ref, p.end(c)
}

// Edit implements chat.Platform.
func (p *Platform) Edit(ctx context.Context, _ *chat.Credentials, ref chat.Ref, out chat.Outgoing) error {
	at, err := p.begin(ctx, "edit")
	if err == nil {
		err = chat.Fit(p.Limit, out)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.screen[ref]; !ok && err == nil {
		err = chat.ErrGone
	}
	if err == nil {
		p.screen[ref] = out
	}
	return p.end(Call{Op: "edit", Ref: ref, Out: out, At: at, Err: err})
}

// Delete implements chat.Platform.
func (p *Platform) Delete(ctx context.Context, _ *chat.Credentials, ref chat.Ref) error {
	at, err := p.begin(ctx, "delete")
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.drop(ref)
	}
	return p.end(Call{Op: "delete", Ref: ref, At: at, Err: err})
}

func (p *Platform) drop(ref chat.Ref) {
	delete(p.screen, ref)
	p.order = slices.DeleteFunc(p.order, func(r chat.Ref) bool { return r == ref })
}

// Remove takes a message away as a person in the channel would.
func (p *Platform) Remove(ref chat.Ref) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drop(ref)
}

// Channels implements chat.Platform.
func (p *Platform) Channels(context.Context, *chat.Credentials) ([]chat.Channel, error) {
	return p.ChannelList, nil
}

// DirectChannel implements chat.Platform.
func (p *Platform) DirectChannel(_ context.Context, _ *chat.Credentials, userID string) (string, error) {
	return "dm-" + userID, nil
}

// Screen returns what the channel shows, in order.
func (p *Platform) Screen() []chat.Outgoing {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]chat.Outgoing, 0, len(p.order))
	for _, r := range p.order {
		out = append(out, p.screen[r])
	}
	return out
}

// Texts returns the text of each message the channel shows. A card is shown by its title.
func (p *Platform) Texts() []string {
	var out []string
	for _, o := range p.Screen() {
		if o.Card != nil {
			out = append(out, fmt.Sprintf("card: %s", o.Card.Title))
			continue
		}
		out = append(out, o.Text)
	}
	return out
}

// Calls returns every request so far.
func (p *Platform) Calls() []Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// Most is the most requests that were ever under way at once.
func (p *Platform) Most() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.most
}
