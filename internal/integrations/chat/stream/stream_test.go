package stream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

const base = "https://marmot.example.com"

type sink interface{ Event(name string, data any) }

var _ sink = (*Stream)(nil)

// run starts a stream in a bubble with its own clock, where a wait takes no time.
func run(t *testing.T, change func(*chattest.Platform, *Config), f func(t *testing.T, p *chattest.Platform, s *Stream)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		p := chattest.NewPlatform()
		cfg := Config{Platform: p, Creds: &chat.Credentials{BotToken: "x"}, To: chat.Target{ChannelID: "c", ThreadID: "t"}, Direct: true, LinkBase: base, MoreURL: base + "/?ask=1"}
		if change != nil {
			change(p, &cfg)
		}
		s, err := Start(t.Context(), cfg)
		require.NoError(t, err)
		f(t, p, s)
	})
}

func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func ops(p *chattest.Platform) string {
	var out []string
	for _, c := range p.Calls() {
		o := c.Op
		if c.Err != nil {
			o += "!"
		}
		out = append(out, o)
	}
	return strings.Join(out, " ")
}

func TestThePlaceholderIsPostedAtOnceAndBecomesTheAnswer(t *testing.T) {
	var posted []chat.Ref
	run(t, func(_ *chattest.Platform, c *Config) {
		c.Posted = func(_ context.Context, r chat.Ref, _ chat.Outgoing) { posted = append(posted, r) }
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		assert.Equal(t, []string{"Working on it"}, p.Texts())
		assert.Equal(t, "t", p.Calls()[0].To.ThreadID)
		s.Event("text", map[string]string{"text": "There are "})
		after(2 * time.Second)
		assert.Equal(t, []string{"There are "}, p.Texts())
		s.Event("text", map[string]string{"text": "**4**."})
		s.Event("turn", map[string]string{"id": "1"})
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"There are **4**."}, p.Texts())
		assert.Equal(t, posted, s.Refs())
		assert.Len(t, posted, 1)
		require.Error(t, s.Finish(t.Context()))
	})
}

func TestEditsKeepTheIntervalAndTheLatestTextWins(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) { p.Took = 700 * time.Millisecond }, func(t *testing.T, p *chattest.Platform, s *Stream) {
		for i := range 100 {
			s.Text(fmt.Sprintf("%d ", i))
			time.Sleep(100 * time.Millisecond)
		}
		require.NoError(t, s.Finish(t.Context()))
		calls := p.Calls()
		assert.Equal(t, 1, p.Most(), "never two requests at once")
		for i := 2; i < len(calls)-1; i++ {
			assert.GreaterOrEqual(t, calls[i].At.Sub(calls[i-1].At), p.Took+time.Second)
			assert.Greater(t, len(calls[i].Out.Text), len(calls[i-1].Out.Text))
		}
		assert.Less(t, len(calls), 10)
		assert.True(t, strings.HasSuffix(p.Texts()[0], "98 99 "))
	})
}

func TestUnchangedTextIsNotSentAgain(t *testing.T) {
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("Hello")
		after(5 * time.Second)
		s.Text("")
		s.Text(" **wor")
		after(5 * time.Second)
		assert.Equal(t, []string{"Hello "}, p.Texts(), "a format that is not closed is held back")
		s.Say("Hello ")
		after(5 * time.Second)
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, "send edit edit", ops(p))
	})
}

func TestRetractedTextIsTakenBackEverywhere(t *testing.T) {
	var removed int
	run(t, func(_ *chattest.Platform, c *Config) { c.Removed = func(context.Context, chat.Ref) { removed++ } }, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Say("First, the costs.")
		s.Text(strings.Repeat("wrong ", 700))
		after(20 * time.Second)
		require.Len(t, p.Texts(), 3)
		s.Event("retract", map[string]string{})
		after(20 * time.Second)
		assert.Equal(t, []string{"First, the costs."}, p.Texts())
		assert.Equal(t, 2, removed)
		s.Text("Right.")
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"First, the costs.\n\nRight."}, p.Texts())
	})
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("wrong")
		after(3 * time.Second)
		s.Retract()
		after(3 * time.Second)
		assert.Equal(t, []string{"Working on it"}, p.Texts())
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{noAnswer}, p.Texts())
	})
}

func TestRetractedTextThatCannotBeDeletedIsWrittenOver(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, _ int) error {
			if op == "delete" {
				return &chat.APIError{Status: 400}
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text(strings.Repeat("wrong ", 1000))
		after(20 * time.Second)
		s.Retract()
		after(20 * time.Second)
		assert.Equal(t, []string{"Working on it", takenBack, takenBack, takenBack}, p.Texts())
		s.Text(strings.Repeat("right ", 500))
		require.NoError(t, s.Finish(t.Context()))
		got := p.Texts()
		assert.Len(t, got, 4)
		assert.NotContains(t, strings.Join(got, ""), "wrong")
		assert.Equal(t, 500, strings.Count(strings.Join(got, ""), "right"))
	})
}

func TestARetractDuringAnEditIsNotOvertaken(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) { p.Took = 3 * time.Second }, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("wrong")
		time.Sleep(2 * time.Second) // the edit is on its way
		s.Retract()
		s.Text("right")
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"right"}, p.Texts())
		assert.Equal(t, 1, p.Most())
	})
}

func TestARateLimitIsWaitedOutWithTheNewestText(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, n int) error {
			if op == "edit" && n == 1 {
				return &chat.RateLimitedError{After: 20 * time.Second}
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("old")
		after(10 * time.Second)
		s.Text(" new")
		after(15 * time.Second)
		calls := p.Calls()
		require.Len(t, calls, 3)
		assert.GreaterOrEqual(t, calls[2].At.Sub(calls[1].At), 20*time.Second)
		assert.Equal(t, "old new", calls[2].Out.Text)
		require.NoError(t, s.Finish(t.Context()))
	})
}

func TestAfterThreeFailedEditsTheAnswerIsSentAnew(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, _ int) error {
			if op == "edit" {
				return chat.ErrUnreachable
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("one")
		after(30 * time.Second)
		s.Text(" two")
		after(30 * time.Second)
		assert.Equal(t, "send edit! edit! edit!", ops(p), "no more edits after the third")
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"one two"}, p.Texts())
	})
}

func TestAFailureThatPassesIsForgotten(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, n int) error {
			if op == "edit" && n%3 != 0 {
				return chat.ErrUnreachable
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		for i := range 4 {
			s.Text(fmt.Sprint(i))
			after(10 * time.Second)
		}
		assert.Equal(t, []string{"0123"}, p.Texts())
		require.NoError(t, s.Finish(t.Context()))
	})
}

func TestWhatCannotBeEditedNorDeletedIsSaidToBeReplaced(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, n int) error {
			if op == "delete" || op == "edit" && n > 1 {
				return &chat.APIError{Status: 400}
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("wrong")
		after(3 * time.Second)
		s.Retract()
		s.Text("right")
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"wrong", replaces, "right"}, p.Texts())
	})
}

func TestTheLastEditWaitsFiveSecondsAndNoLonger(t *testing.T) {
	for wait, want := range map[time.Duration]string{4 * time.Second: "send edit! edit", 9 * time.Second: "send edit! delete send"} {
		run(t, func(p *chattest.Platform, _ *Config) {
			p.Fail = func(op string, n int) error {
				if op == "edit" && n == 1 {
					return &chat.RateLimitedError{After: wait}
				}
				return nil
			}
		}, func(t *testing.T, p *chattest.Platform, s *Stream) {
			start := time.Now()
			s.Text("done")
			require.NoError(t, s.Finish(t.Context()))
			assert.Equal(t, want, ops(p))
			assert.Equal(t, []string{"done"}, p.Texts())
			assert.LessOrEqual(t, time.Since(start), 5*time.Second)
		})
	}
}

func TestALateAnswerIsBetterThanNone(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		until := time.Now().Add(40 * time.Second)
		p.Fail = func(_ string, _ int) error {
			if left := time.Until(until); left > 0 && left < 40*time.Second {
				return &chat.RateLimitedError{After: left}
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		time.Sleep(time.Second)
		s.Text("done")
		require.NoError(t, s.Finish(t.Context()))
		texts := p.Texts()
		assert.Equal(t, "done", texts[len(texts)-1])
	})
}

func TestAMessageSomeoneDeletedIsNotEditedAgain(t *testing.T) {
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		p.Remove(p.Calls()[0].Ref)
		s.Text("a")
		after(10 * time.Second)
		s.Text("b")
		after(10 * time.Second)
		assert.Equal(t, "send edit!", ops(p))
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"ab"}, p.Texts())
	})
}

func TestANewMessageThatMayHaveArrivedIsNotSentAgainWhileWriting(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, n int) error {
			if op == "send" && n == 2 {
				return chat.ErrUnreachable
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text(strings.Repeat("word ", 600))
		after(time.Minute)
		assert.Equal(t, "send edit send!", ops(p))
		require.NoError(t, s.Finish(t.Context()))
		assert.Len(t, p.Texts(), 2)
	})
}

func TestLongAnswersStopAtTheCapWithALink(t *testing.T) {
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text(strings.Repeat("a long paragraph of words\n\n", 1000))
		after(30 * time.Second)
		assert.Len(t, p.Texts(), 6)
		card := chat.Outgoing{Card: &chat.Card{Title: "Orders"}}
		require.NoError(t, s.Finish(t.Context(), card, card))
		got := p.Texts()
		require.Len(t, got, 6)
		assert.True(t, strings.HasSuffix(got[3], "\n\n[See the rest in Marmot]("+base+"/?ask=1)"))
		assert.Equal(t, []string{"card: Orders", "card: Orders"}, got[4:])
	})
}

func TestTooManyCardsAreCutWithALink(t *testing.T) {
	cards := make([]chat.Outgoing, 9)
	for i := range cards {
		cards[i] = chat.Outgoing{Card: &chat.Card{Title: fmt.Sprint(i)}}
	}
	for _, text := range []string{"Here:", ""} {
		run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
			s.Text(text)
			require.NoError(t, s.Finish(t.Context(), cards...))
			got := p.Texts()
			assert.Len(t, got, 6)
			assert.Contains(t, got[0], "See the rest in Marmot")
			assert.Equal(t, "card: 4", got[5])
		})
	}
}

func TestACardAloneTakesThePlaceOfThePlaceholder(t *testing.T) {
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		require.NoError(t, s.Finish(t.Context(), chat.Outgoing{Card: &chat.Card{Title: "A"}}, chat.Outgoing{Card: &chat.Card{Title: "B"}}))
		assert.Equal(t, []string{"card: A", "card: B"}, p.Texts())
		assert.Equal(t, "send edit send", ops(p))
	})
}

func TestACardThatIsTooLargeIsSentAsText(t *testing.T) {
	run(t, nil, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("Here:")
		big := chat.Outgoing{Card: &chat.Card{Title: "Big", Body: strings.Repeat("word ", 900), URL: base + "/x"}, Buttons: []chat.Button{{ID: "a", Label: "Claim"}}}
		require.NoError(t, s.Finish(t.Context(), big))
		last := p.Screen()[1]
		assert.Nil(t, last.Card)
		assert.Contains(t, last.Text, "(shortened)")
		assert.Contains(t, last.Text, base+"/x")
		assert.Len(t, last.Buttons, 1)
	})
}

func TestAnAnswerIsFinishedAfterItsTurnTimedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := chattest.NewPlatform()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		s, err := Start(ctx, Config{Platform: p, To: chat.Target{ChannelID: "c"}})
		require.NoError(t, err)
		s.Text("part")
		after(10 * time.Second)
		s.Say("The turn took too long.")
		require.NoError(t, s.Finish(t.Context()))
		assert.Equal(t, []string{"The turn took too long."}, p.Texts())
		s.Text("late")
	})
}

func TestThereIsNoStreamWithoutAPlaceholder(t *testing.T) {
	p := chattest.NewPlatform()
	boom := errors.New("boom")
	p.Fail = func(string, int) error { return boom }
	_, err := Start(t.Context(), Config{Platform: p})
	require.ErrorIs(t, err, boom)
}

func TestRefusedCredentialsEndTheAnswerAtOnce(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(_ string, n int) error {
			if n > 1 || len(p.Calls()) > 0 {
				return &chat.APIError{Status: 401}
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("a")
		after(30 * time.Second)
		require.ErrorIs(t, s.Finish(t.Context()), chat.ErrFatal)
		assert.LessOrEqual(t, len(p.Calls()), 5)
	})
}

func TestAnAnswerWhoseEditPanicsIsSentAnew(t *testing.T) {
	run(t, func(p *chattest.Platform, _ *Config) {
		p.Fail = func(op string, _ int) error {
			if op == "edit" {
				panic("edit")
			}
			return nil
		}
	}, func(t *testing.T, p *chattest.Platform, s *Stream) {
		s.Text("Seven.")
		after(5 * time.Second)
		require.NoError(t, s.Finish(t.Context()))
		assert.Contains(t, p.Texts(), "Seven.")
	})
}
