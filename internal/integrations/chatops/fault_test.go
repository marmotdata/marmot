package chatops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// brokenTalk panics at whatever it is given.
type brokenTalk struct{ Conversation }

func (brokenTalk) Allow(string, chat.Actor, string) bool { panic("allow") }

func (brokenTalk) Press(context.Context, string, chat.Press) chat.PressResult { panic("press") }

func (brokenTalk) Command(context.Context, string, chat.Command) chat.Outgoing { panic("command") }

func (brokenTalk) Message(context.Context, string, chat.Inbound) error { panic("message") }

func TestAHandlerThatPanicsAnswersThatItWentWrong(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	w.svc.SetConversation(brokenTalk{})
	assert.ErrorIs(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: actor("ada"), Direct: true, Text: "hi"}), fault.Err)
	assert.Equal(t, chat.PressResult{Reply: replyTryLater}, h.Press(w.ctx, chat.Press{EventID: "2", Actor: actor("ada"), Direct: true, ButtonID: "conv:x"}))
	out := h.Command(w.ctx, chat.Command{EventID: "3", Actor: actor("ada"), Direct: true, Name: "new"})
	assert.Equal(t, replyTryLater, out.Text)
}

// breaksOnce panics the first time it listens.
type breaksOnce struct {
	*platform
	broke chan struct{}
}

func (p breaksOnce) Listen(ctx context.Context, creds *chat.Credentials, cur chat.Cursor, h chat.Handler) error {
	select {
	case p.broke <- struct{}{}:
		panic("listen")
	default:
		return p.platform.Listen(ctx, creds, cur, h)
	}
}

func TestAListenerThatPanicsListensAgain(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	p := breaksOnce{w.fake, make(chan struct{}, 1)}
	w.platforms = []chat.Platform{p}
	s := w.replica(NewConnections(w.db, w.encryptor, p))
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { heard, _ := w.fake.heard(); return len(heard) > 0 && holder(s) })
	assert.Len(t, p.broke, 1)
}

func TestANoticeThatPanicsHoldsUpNoOther(t *testing.T) {
	tl := newTelling(t)
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventResult}})
	tl.ran(tl.task, "succeeded", "completed")
	tl.ran(tl.task, "succeeded", "completed")
	first := true
	tl.fake.Fail = func(string, int) error {
		if first {
			first = false
			panic("send")
		}
		return errors.New("later")
	}
	tl.notice()
	assert.False(t, first)
	assert.Equal(t, 1, tl.count(`chat_destinations WHERE last_error IS NOT NULL`))
	tl.now, tl.fake.Fail = tl.now.Add(time.Minute), nil
	tl.notice()
	assert.Len(t, tl.cards(), 2, "both are told in the end")
}
