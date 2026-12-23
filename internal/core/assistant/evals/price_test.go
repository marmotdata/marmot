package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// This file is what a launch may spend: the prices, what each request cost, and the limit that is looked at before every one.

// cacheWriteFactor is what a write to the model's cache is counted at when its price is not given, as a share of plain input. A provider that charges for a write charges this much for the cache the assistant asks for.
const cacheWriteFactor = 1.25

var (
	errSpent     = errors.New("not sent: the launch reached MARMOT_EVAL_MAX_USD")
	errUnmetered = errors.New("not sent: the model's API does not say how many tokens a request used, so MARMOT_EVAL_MAX_USD cannot hold")
)

// pricing is what a million tokens cost, and the most a launch may cost, where 0 is no limit.
type pricing struct{ input, output, cacheRead, cacheWrite, max float64 }

// readPricing reads the prices and the limit. A model anywhere but on this machine or a private address may cost money, so it needs both prices and a limit, and a limit always needs both prices: without them every run would seem free and the limit would never be reached.
func readPricing(getenv func(string) string, baseURL string) (pricing, error) {
	var p pricing
	var problems []error
	amount := func(name string, unset float64) float64 {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return unset
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			problems = append(problems, fmt.Errorf("%s is %q: it is an amount in USD, 0 or more", name, v))
			return unset
		}
		return f
	}
	p.input, p.output = amount("MARMOT_EVAL_PRICE_INPUT", 0), amount("MARMOT_EVAL_PRICE_OUTPUT", 0)
	p.max = amount("MARMOT_EVAL_MAX_USD", 0)
	p.cacheRead, p.cacheWrite = amount("MARMOT_EVAL_PRICE_CACHE_READ", p.input), amount("MARMOT_EVAL_PRICE_CACHE_WRITE", p.input*cacheWriteFactor)
	if len(problems) > 0 {
		return p, errors.Join(problems...)
	}
	priced := p.input > 0 && p.output > 0
	switch {
	case !local(baseURL) && (!priced || p.max == 0):
		return p, errors.New("the model is not on this machine or a private address, so it may cost money: set MARMOT_EVAL_PRICE_INPUT, MARMOT_EVAL_PRICE_OUTPUT and MARMOT_EVAL_MAX_USD, each above 0")
	case p.max > 0 && !priced:
		return p, errors.New("MARMOT_EVAL_MAX_USD needs MARMOT_EVAL_PRICE_INPUT and MARMOT_EVAL_PRICE_OUTPUT, each above 0, or it would never be reached")
	}
	return p, nil
}

// local reports whether an API's address is this machine or a private one. A name is never looked up, so any but localhost counts as somewhere else, and so does no address at all, which is the provider's own.
func local(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// cost is what these tokens cost. Input counts those read from and written to the cache too, so they are taken out of it first.
func (p pricing) cost(u llm.TokenUsage) float64 {
	plain := max(0, u.Input-u.CacheRead-u.CacheWrite)
	return (float64(plain)*p.input + float64(u.CacheRead)*p.cacheRead + float64(u.CacheWrite)*p.cacheWrite + float64(u.Output)*p.output) / 1e6
}

// spending is what a launch has cost so far.
type spending struct {
	pricing
	mu    sync.Mutex
	usd   float64
	block error
}

// refuse says why no more requests may be sent, or is nil.
func (s *spending) refuse() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.block == nil && s.max > 0 && s.usd >= s.max {
		s.block = errSpent
	}
	return s.block
}

func (s *spending) add(u llm.TokenUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usd += s.cost(u)
	if s.max > 0 && u.Input == 0 {
		s.block = errUnmetered
	}
}

func (s *spending) total() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usd
}

// limited is a model that is sent nothing more once the launch has cost its limit, in the middle of a conversation too.
type limited struct {
	llm.ChatModel
	spending *spending
}

func (m limited) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c, err := m.ChatModel.Chat(scope, system, tools, history)
	if err != nil {
		return nil, err
	}
	return &limitedChat{Chat: c, spending: m.spending}, nil
}

type limitedChat struct {
	llm.Chat
	spending *spending
}

func (c *limitedChat) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	return c.SendStream(ctx, turn, nil)
}

func (c *limitedChat) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	if err := c.spending.refuse(); err != nil {
		return nil, err
	}
	reply, err := c.Chat.SendStream(ctx, turn, onText)
	if err == nil {
		c.spending.add(reply.Usage)
	}
	return reply, err
}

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
			_, err := readPricing(func(k string) string { return c.env[k] }, c.url)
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
		require.True(t, local(u), u)
	}
	for _, u := range []string{"", "https://api.example.com/v1", "http://8.8.8.8/v1", "http://172.32.0.1", "http://localhost.example.com", "http://127.0.0.1.example.com", "http://127.0.0.1@example.com/v1", "127.0.0.1:11434", "http://0.0.0.0"} {
		require.False(t, local(u), u)
	}
}

func TestCachedTokensAreNeverCountedBelowTheirPrice(t *testing.T) {
	read := func(env map[string]string) pricing {
		p, err := readPricing(func(k string) string { return env[k] }, "http://127.0.0.1")
		require.NoError(t, err)
		return p
	}
	// 100,000 plain, 600,000 read, 300,000 written and 10,000 out
	u := llm.TokenUsage{Input: 1_000_000, CacheRead: 600_000, CacheWrite: 300_000, Output: 10_000}
	env := map[string]string{"MARMOT_EVAL_PRICE_INPUT": "4", "MARMOT_EVAL_PRICE_OUTPUT": "20"}
	require.InDelta(t, 0.4+2.4+1.5+0.2, read(env).cost(u), 1e-9)
	env["MARMOT_EVAL_PRICE_CACHE_READ"], env["MARMOT_EVAL_PRICE_CACHE_WRITE"] = "0.4", "8"
	require.InDelta(t, 0.4+0.24+2.4+0.2, read(env).cost(u), 1e-9)
	env["MARMOT_EVAL_PRICE_CACHE_READ"] = "0"
	require.InDelta(t, 0.4+0+2.4+0.2, read(env).cost(u), 1e-9)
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
	s := &spending{pricing: pricing{input: 1, output: 1, max: 2.5}}
	send := func() error {
		chat, err := limited{ChatModel: model, spending: s}.Chat("", "", nil, nil)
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
	require.ErrorIs(t, send(), errSpent)
	require.Equal(t, 3, model.sent)
	require.InDelta(t, 3.0, s.total(), 1e-9)
	require.ErrorIs(t, send(), errSpent)
	require.Equal(t, 3, model.sent)
	chat, err := limited{ChatModel: model, spending: s}.Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.Send(t.Context(), llm.Turn{})
	require.ErrorIs(t, err, errSpent)
}

func TestARunIsCutShortOnlyByTheLimit(t *testing.T) {
	require.True(t, cutShort([]step{{Text: "19"}, {Error: errSpent.Error(), Unsent: true}}))
	require.False(t, cutShort([]step{{Text: "19"}, {Error: "503 overloaded"}, {Error: "error parsing tool call", Garbled: true}}))
}

func TestWithoutALimitNothingIsHeldBack(t *testing.T) {
	model := &metered{}
	chat, err := limited{ChatModel: model, spending: &spending{}}.Chat("", "", nil, nil)
	require.NoError(t, err)
	for range 5 {
		_, err := chat.SendStream(t.Context(), llm.Turn{}, nil)
		require.NoError(t, err)
	}
	require.Equal(t, 5, model.sent)
}

func TestAnAPIThatNamesNoTokensIsNotAskedTwiceUnderALimit(t *testing.T) {
	model := &metered{usage: llm.TokenUsage{Output: 10}}
	s := &spending{pricing: pricing{input: 1, output: 1, max: 5}}
	chat, err := limited{ChatModel: model, spending: s}.Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.ErrorIs(t, err, errUnmetered)
	require.Equal(t, 1, model.sent)

	// A request that failed has no tokens to name, and says nothing about the API
	failing := &metered{err: errors.New("overloaded")}
	s = &spending{pricing: s.pricing}
	chat, err = limited{ChatModel: failing, spending: s}.Chat("", "", nil, nil)
	require.NoError(t, err)
	_, err = chat.SendStream(t.Context(), llm.Turn{}, nil)
	require.ErrorContains(t, err, "overloaded")
	require.NoError(t, s.refuse())
}
