package chattest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Handler records what a platform hands over. The On functions answer in its place when they are set, and are called without a lock held, so they may block.
type Handler struct {
	OnMessage func(ctx context.Context, in chat.Inbound) error
	OnCommand func(ctx context.Context, cmd chat.Command) chat.Outgoing
	OnPress   func(ctx context.Context, p chat.Press) chat.PressResult
	// Direct is what DirectChannels returns.
	Direct []string

	mu        sync.Mutex
	messages  []chat.Inbound
	commands  []chat.Command
	presses   []chat.Press
	changes   []chat.ChannelChange
	connected []bool
}

// NewHandler returns a Handler that accepts everything and answers nothing.
func NewHandler() *Handler { return &Handler{} }

// Message implements chat.Handler.
func (h *Handler) Message(ctx context.Context, in chat.Inbound) error {
	h.mu.Lock()
	h.messages = append(h.messages, in)
	h.mu.Unlock()
	if h.OnMessage != nil {
		return h.OnMessage(ctx, in)
	}
	return nil
}

// Command implements chat.Handler.
func (h *Handler) Command(ctx context.Context, cmd chat.Command) chat.Outgoing {
	h.mu.Lock()
	h.commands = append(h.commands, cmd)
	h.mu.Unlock()
	if h.OnCommand != nil {
		return h.OnCommand(ctx, cmd)
	}
	return chat.Outgoing{}
}

// Press implements chat.Handler.
func (h *Handler) Press(ctx context.Context, p chat.Press) chat.PressResult {
	h.mu.Lock()
	h.presses = append(h.presses, p)
	h.mu.Unlock()
	if h.OnPress != nil {
		return h.OnPress(ctx, p)
	}
	return chat.PressResult{}
}

// ChannelChanged implements chat.ChannelWatcher.
func (h *Handler) ChannelChanged(_ context.Context, c chat.ChannelChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.changes = append(h.changes, c)
}

// DirectChannels implements chat.DirectChannels.
func (h *Handler) DirectChannels(context.Context) ([]string, error) { return h.Direct, nil }

// Connected implements chat.Handler.
func (h *Handler) Connected(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.connected = append(h.connected, on)
}

// Messages returns the messages so far, each delivery on its own.
func (h *Handler) Messages() []chat.Inbound { return list(h, &h.messages) }

// Commands returns the commands so far.
func (h *Handler) Commands() []chat.Command { return list(h, &h.commands) }

// Presses returns the presses so far.
func (h *Handler) Presses() []chat.Press { return list(h, &h.presses) }

// Changes returns the channel changes so far.
func (h *Handler) Changes() []chat.ChannelChange { return list(h, &h.changes) }

// ConnectedStates returns each report of the connection going up or down.
func (h *Handler) ConnectedStates() []bool { return list(h, &h.connected) }

func list[T any](h *Handler, from *[]T) []T {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(*from)
}

// WaitConnected waits for the client's last report of its connection to be want.
func (h *Handler) WaitConnected(want bool) error {
	return Eventually(func() bool {
		s := h.ConnectedStates()
		return len(s) > 0 && s[len(s)-1] == want
	})
}

// Eventually waits for ok to become true.
func Eventually(ok func() bool) error {
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return nil
		}
	}
	return errors.New("it did not happen in time")
}

// Cursor is a chat.Cursor in memory.
type Cursor struct {
	// Fail, when set, is what Save returns.
	Fail func() error

	mu    sync.Mutex
	n     int64
	saves []int64
}

// NewCursor returns a cursor that stands at n.
func NewCursor(n int64) *Cursor { return &Cursor{n: n} }

// Load implements chat.Cursor.
func (c *Cursor) Load(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, nil
}

// Save implements chat.Cursor.
func (c *Cursor) Save(_ context.Context, n int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Fail != nil {
		if err := c.Fail(); err != nil {
			return err
		}
	}
	c.n = n
	c.saves = append(c.saves, n)
	return nil
}

// Saves returns what was saved, in order.
func (c *Cursor) Saves() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.saves)
}
