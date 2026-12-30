package spend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestAModelThatMayCostMoneyNeedsPricesAndALimit(t *testing.T) {
	const input, output, limit = "MARMOT_EVAL_PRICE_INPUT", "MARMOT_EVAL_PRICE_OUTPUT", "MARMOT_EVAL_MAX_USD"
	const away, here = "https://models.example.com/v1", "http://127.0.0.1:11434/v1"
	all := map[string]string{input: "3", output: "15", limit: "2.5"}
	without := func(name, instead string) map[string]string {
		m := map[string]string{input: "3", output: "15", limit: "2.5"}
		m[name] = instead
		return m
	}
	for name, c := range map[string]struct {
		env  map[string]string
		url  string
		want string
	}{
		"everything set":                             {all, away, ""},
		"nothing set":                                {nil, away, "may cost money"},
		"nothing set, the provider's own API":        {nil, "", "may cost money"},
		"no input price":                             {without(input, ""), away, "may cost money"},
		"no output price":                            {without(output, ""), away, "may cost money"},
		"no limit":                                   {without(limit, ""), away, "may cost money"},
		"a price of nothing":                         {without(output, "0"), away, "may cost money"},
		"a limit of nothing":                         {without(limit, "0"), away, "may cost money"},
		"nothing set, on this machine":               {nil, here, ""},
		"a limit without a price, on this machine":   {without(input, ""), here, "never be reached"},
		"a price that is no number":                  {without(input, "$3"), away, input + ` is "$3"`},
		"a limit that is no number":                  {without(limit, "2,50"), away, limit + ` is "2,50"`},
		"a limit that is no number, on this machine": {map[string]string{limit: "ten"}, here, limit + ` is "ten"`},
		"a negative price":                           {without(output, "-1"), away, output + ` is "-1"`},
		"a negative limit":                           {without(limit, "-1"), away, limit + ` is "-1"`},
		"a limit that is NaN":                        {without(limit, "NaN"), away, limit + ` is "NaN"`},
		"a limit without end":                        {without(limit, "Inf"), away, limit + ` is "Inf"`},
		"a negative cache price":                     {without("MARMOT_EVAL_PRICE_CACHE_WRITE", "-2"), away, `MARMOT_EVAL_PRICE_CACHE_WRITE is "-2"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadPricing(func(k string) string { return c.env[k] }, c.url)
			if c.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, c.want)
		})
	}
}

func TestWhichModelsAreLocal(t *testing.T) {
	for _, u := range []string{"http://localhost:11434/v1", "http://127.0.0.1/v1", "http://[::1]:8000", "http://10.1.2.3/v1", "http://192.168.1.20:11434", "http://172.16.0.9", "http://169.254.1.1", "http://[fd00::1]:80"} {
		require.True(t, Local(u), u)
	}
	for _, u := range []string{"", "https://api.example.com/v1", "http://8.8.8.8/v1", "http://172.32.0.1", "http://localhost.example.com", "http://127.0.0.1.example.com", "http://127.0.0.1@example.com/v1", "127.0.0.1:11434", "http://0.0.0.0"} {
		require.False(t, Local(u), u)
	}
}

func TestCachedTokensAreNeverCountedBelowTheirPrice(t *testing.T) {
	read := func(env map[string]string) Pricing {
		p, err := ReadPricing(func(k string) string { return env[k] }, "http://127.0.0.1")
		require.NoError(t, err)
		return p
	}
	// 100,000 plain, 600,000 read, 300,000 written and 10,000 out
	u := llm.TokenUsage{Input: 1_000_000, CacheRead: 600_000, CacheWrite: 300_000, Output: 10_000}
	env := map[string]string{"MARMOT_EVAL_PRICE_INPUT": "4", "MARMOT_EVAL_PRICE_OUTPUT": "20"}
	require.InDelta(t, 0.4+2.4+1.5+0.2, read(env).Cost(u), 1e-9)
	env["MARMOT_EVAL_PRICE_CACHE_READ"], env["MARMOT_EVAL_PRICE_CACHE_WRITE"] = "0.4", "8"
	require.InDelta(t, 0.4+0.24+2.4+0.2, read(env).Cost(u), 1e-9)
	env["MARMOT_EVAL_PRICE_CACHE_READ"] = "0"
	require.InDelta(t, 0.4+0+2.4+0.2, read(env).Cost(u), 1e-9)
}

// metered answers every request with the same usage.
type metered struct {
	llm.ChatModel
	usage llm.TokenUsage
	err   error
	sent  int
}

func (m *metered) Chat(string, string, []llm.ToolDef, json.RawMessage) (llm.Chat, error) {
	return meteredChat{m: m}, nil
}

func (m *metered) Start(string, []llm.ToolDef) llm.Conversation { return meteredChat{m: m} }

func (c meteredChat) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	return c.SendStream(ctx, turn, nil)
}

type meteredChat struct {
	llm.Chat
	m *metered
}

func (c meteredChat) SendStream(context.Context, llm.Turn, func(string)) (*llm.Reply, error) {
	c.m.sent++
	if c.m.err != nil {
		return nil, c.m.err
	}
	return &llm.Reply{Usage: c.m.usage}, nil
}

func TestTheLimitIsLookedAtBeforeEveryRequest(t *testing.T) {
	// A dollar a request
	model := &metered{usage: llm.TokenUsage{Input: 1_000_000}}
	s := &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 2.5}}
	send := func() error {
		chat, err := s.Limit(model).Chat("", "", nil, nil)
		require.NoError(t, err)
		for range 2 {
			if _, err := chat.SendStream(t.Context(), llm.Turn{}, nil); err != nil {
				return err
			}
		}
		return nil
	}
	require.NoError(t, send())
	// The third request goes over, and the fourth, in the same conversation, is not sent
	require.ErrorIs(t, send(), ErrSpent)
	require.Equal(t, 3, model.sent)
	require.InDelta(t, 3.0, s.Total(), 1e-9)
	require.ErrorIs(t, send(), ErrSpent)
	require.Equal(t, 3, model.sent)
	chat, err := s.Limit(model).Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.Send(t.Context(), llm.Turn{})
	require.ErrorIs(t, err, ErrSpent)
}

func TestRepliesThatBreakOffCountTowardsTheLimit(t *testing.T) {
	model := &metered{err: errors.New("chat completions api: the reply broke off")}
	s := &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 0.01}}
	chat, err := s.Limit(model).Chat("", strings.Repeat("instructions ", 1000), nil, nil)
	require.NoError(t, err)
	for range 1000 {
		_, _ = chat.SendStream(t.Context(), llm.Turn{Text: "x"}, nil)
	}
	require.InDelta(t, 3, model.sent, 1, "about four thousand tokens each")

	s = &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 1}}
	chat, err = s.Limit(model).Chat("s", "short", nil, nil)
	require.NoError(t, err)
	s.Add(llm.TokenUsage{Input: 5000, Output: 4000})
	require.InDelta(t, 0.009, s.dearest, 1e-9)
	total := s.Total()
	_, _ = chat.SendStream(t.Context(), llm.Turn{Text: "x"}, nil)
	require.InDelta(t, total+0.009, s.Total(), 1e-9, "like the dearest so far")

	model.err = &llm.StatusError{StatusCode: 429}
	_, _ = chat.SendStream(t.Context(), llm.Turn{Text: "x"}, nil)
	require.InDelta(t, total+0.009, s.Total(), 1e-9, "one that was turned away costs nothing")
}

func TestWithoutALimitNothingIsHeldBack(t *testing.T) {
	model := &metered{}
	chat, err := (&Spending{}).Limit(model).Chat("", "", nil, nil)
	require.NoError(t, err)
	for range 5 {
		_, err := chat.SendStream(t.Context(), llm.Turn{}, nil)
		require.NoError(t, err)
	}
	require.Equal(t, 5, model.sent)
}

func TestAnAPIThatNamesNoTokensIsNotAskedTwiceUnderALimit(t *testing.T) {
	model := &metered{usage: llm.TokenUsage{Output: 10}}
	s := &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 5}}
	chat, err := s.Limit(model).Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.ErrorIs(t, err, ErrUnmetered)
	require.Equal(t, 1, model.sent)

	// A request that failed has no tokens to name, and says nothing about the API
	failing := &metered{err: errors.New("overloaded")}
	s = &Spending{Pricing: s.Pricing}
	chat, err = s.Limit(failing).Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.ErrorContains(t, err, "overloaded")
	require.NoError(t, s.Refuse())
}

func TestTheLimitHoldsForAConversationThatIsNotStored(t *testing.T) {
	model := &metered{usage: llm.TokenUsage{Input: 1_000_000}}
	s := &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 1}}
	c := s.Limit(model).Start("", nil)
	_, err := c.Send(t.Context(), llm.Turn{})
	require.NoError(t, err)
	_, err = c.Send(t.Context(), llm.Turn{})
	require.ErrorIs(t, err, ErrSpent)
	require.Equal(t, 1, model.sent)
}

// stream answers each request in turn with one of these replies, written as an API streams them.
func stream(t *testing.T, replies ...string) (llm.ChatModel, *int) {
	t.Helper()
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, replies[min(sent, len(replies)-1)])
		sent++
	}))
	t.Cleanup(srv.Close)
	m, err := llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL, Model: "stub"})
	require.NoError(t, err)
	return m, &sent
}

const (
	said   = `data: {"model":"stub","choices":[{"delta":{"content":"19"},"finish_reason":"stop"}]}` + "\n\n"
	named  = `data: {"choices":[],"usage":{"prompt_tokens":5000,"completion_tokens":4000}}` + "\n\ndata: [DONE]\n\n"
	broken = `data: {"error":{"message":"the stream was interrupted"}}` + "\n\n"
)

func TestAReplyCutOffBeforeItsTokenCountDoesNotStopALaunch(t *testing.T) {
	model, sent := stream(t, said+named, said)
	s := &Spending{Pricing: Pricing{Input: 1, Output: 1, Max: 0.03}}
	chat, err := s.Limit(model).Chat("s", "short", nil, nil)
	require.NoError(t, err)
	for range 2 {
		_, err = chat.Send(t.Context(), llm.Turn{Text: "x"})
		require.NoError(t, err)
	}
	require.NoError(t, s.Refuse())
	require.InDelta(t, 0.018, s.Total(), 1e-9, "the second like the first")
	for err == nil {
		_, err = chat.Send(t.Context(), llm.Turn{Text: "x"})
	}
	require.ErrorIs(t, err, ErrSpent, "the limit still holds")
	require.Equal(t, 4, *sent)
}

var errAny = errors.New("broke off")

func TestEachReplyThatBreaksOffIsCountedBeforeTheNextIsAskedFor(t *testing.T) {
	prices := Pricing{Input: 1, Output: 1, Max: 1}
	for _, c := range []struct {
		name    string
		replies []string
		max     float64
		sent    int
		usd     float64
		err     error
	}{
		{name: "mended", replies: []string{said + named, broken, said + named}, max: 1, sent: 3, usd: 0.027},
		{name: "mended after two", replies: []string{said + named, broken, broken, said + named}, max: 1, sent: 4, usd: 0.036},
		{name: "ended", replies: []string{said + named, broken}, max: 1, sent: 4, usd: 0.036, err: errAny},
		{name: "held back", replies: []string{said + named, broken}, max: 0.018, sent: 2, usd: 0.018, err: ErrSpent},
	} {
		t.Run(c.name, func(t *testing.T) {
			model, sent := stream(t, c.replies...)
			prices.Max = c.max
			s := &Spending{Pricing: prices}
			chat, err := s.Limit(model).Chat("s", "short", nil, nil)
			require.NoError(t, err)
			_, err = chat.Send(t.Context(), llm.Turn{Text: "x"})
			require.NoError(t, err)
			_, err = chat.Send(t.Context(), llm.Turn{Text: "x"})
			switch {
			case c.err == nil:
				require.NoError(t, err)
			case errors.Is(c.err, ErrSpent):
				require.ErrorIs(t, err, ErrSpent)
			default:
				require.True(t, llm.BrokeOff(err))
			}
			require.Equal(t, c.sent, *sent)
			require.InDelta(t, c.usd, s.Total(), 1e-9)
		})
	}
}
