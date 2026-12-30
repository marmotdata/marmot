// Package spend is what a launch of the evals may cost: the prices, what each request cost, and the limit that is looked at before every one.
package spend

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

	"github.com/marmotdata/marmot/internal/core/llm"
)

// cacheWriteFactor is what a write to the model's cache is counted at when its price is not given, as a share of plain input. A provider that charges for a write charges this much for the cache the assistant asks for.
const cacheWriteFactor = 1.25

// Why a request was not sent.
var (
	ErrSpent     = errors.New("not sent: the launch reached MARMOT_EVAL_MAX_USD")
	ErrUnmetered = errors.New("not sent: no reply of the model's API has said how many tokens it used, so MARMOT_EVAL_MAX_USD cannot hold")
)

// Pricing is what a million tokens cost, and the most a launch may cost, where 0 is no limit.
type Pricing struct{ Input, Output, CacheRead, CacheWrite, Max float64 }

// ReadPricing reads the prices and the limit. A model anywhere but on this machine or a private address may cost money, so it needs both prices and a limit, and a limit always needs both prices: without them every run would seem free and the limit would never be reached.
func ReadPricing(getenv func(string) string, baseURL string) (Pricing, error) {
	var p Pricing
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
	p.Input, p.Output = amount("MARMOT_EVAL_PRICE_INPUT", 0), amount("MARMOT_EVAL_PRICE_OUTPUT", 0)
	p.Max = amount("MARMOT_EVAL_MAX_USD", 0)
	p.CacheRead, p.CacheWrite = amount("MARMOT_EVAL_PRICE_CACHE_READ", p.Input), amount("MARMOT_EVAL_PRICE_CACHE_WRITE", p.Input*cacheWriteFactor)
	if len(problems) > 0 {
		return p, errors.Join(problems...)
	}
	priced := p.Input > 0 && p.Output > 0
	switch {
	case !Local(baseURL) && (!priced || p.Max == 0):
		return p, errors.New("the model is not on this machine or a private address, so it may cost money: set MARMOT_EVAL_PRICE_INPUT, MARMOT_EVAL_PRICE_OUTPUT and MARMOT_EVAL_MAX_USD, each above 0")
	case p.Max > 0 && !priced:
		return p, errors.New("MARMOT_EVAL_MAX_USD needs MARMOT_EVAL_PRICE_INPUT and MARMOT_EVAL_PRICE_OUTPUT, each above 0, or it would never be reached")
	}
	return p, nil
}

// Address is where a model is asked and in which protocol, by the settings of a launch. The address is empty for the provider's own API.
func Address(getenv func(string) string) (protocol, baseURL string) {
	protocol, baseURL = getenv("MARMOT_EVAL_PROTOCOL"), getenv("MARMOT_EVAL_BASE_URL")
	if protocol == "" {
		protocol = "openai"
		if strings.HasPrefix(getenv("MARMOT_EVAL_MODEL"), "claude") {
			protocol = "anthropic"
		}
	}
	if baseURL == "" && protocol == "openai" {
		baseURL = "http://127.0.0.1:11434/v1"
	}
	return protocol, baseURL
}

// Local reports whether an API's address is this machine or a private one. A name is never looked up, so any but localhost counts as somewhere else, and so does no address at all, which is the provider's own.
func Local(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// Cost is what these tokens cost. Input counts those read from and written to the cache too, so they are taken out of it first.
func (p Pricing) Cost(u llm.TokenUsage) float64 {
	plain := max(0, u.Input-u.CacheRead-u.CacheWrite)
	return (float64(plain)*p.Input + float64(u.CacheRead)*p.CacheRead + float64(u.CacheWrite)*p.CacheWrite + float64(u.Output)*p.Output) / 1e6
}

// Spending is what a launch has cost so far.
type Spending struct {
	Pricing
	// dearest is what the dearest reply so far cost
	dearest float64
	mu      sync.Mutex
	usd     float64
	block   error
}

// Refuse says why no more requests may be sent, or is nil.
func (s *Spending) Refuse() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.block == nil && s.Max > 0 && s.usd >= s.Max {
		s.block = ErrSpent
	}
	return s.block
}

// Add counts what one request, or a run of several, used.
func (s *Spending) Add(u llm.TokenUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usd += s.Cost(u)
	s.dearest = max(s.dearest, s.Cost(u))
	if s.Max > 0 && u.Input == 0 {
		s.block = ErrUnmetered
	}
}

// BrokeOff counts a request of about this many tokens whose reply never came whole, and so names none.
func (s *Spending) BrokeOff(about int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usd += max(s.dearest, s.Cost(llm.TokenUsage{Input: int64(about)}))
}

// Total is what the launch has cost so far, in USD.
func (s *Spending) Total() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usd
}

// Stop ends the launch before its limit, such as at a run that was given all that was left and wanted more.
func (s *Spending) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.block = ErrSpent
}

// Limit is the model that is sent nothing more once the launch has cost its limit, in the middle of a conversation too.
func (s *Spending) Limit(m llm.ChatModel) llm.ChatModel { return limited{ChatModel: m, spending: s} }

type limited struct {
	llm.ChatModel
	spending *Spending
}

func (m limited) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c, err := m.ChatModel.Chat(scope, system, tools, history)
	if err != nil {
		return nil, err
	}
	return &limitedChat{Chat: c, spending: m.spending, sent: size(system, tools, history)}, nil
}

func (m limited) Start(system string, tools []llm.ToolDef) llm.Conversation {
	return &limitedConversation{Conversation: m.ChatModel.Start(system, tools), spending: m.spending, sent: size(system, tools)}
}

type limitedConversation struct {
	llm.Conversation
	spending *Spending
	sent     int
}

func (c *limitedConversation) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	c.sent += size(turn)
	return c.spending.ask(ctx, c.sent, func(ctx context.Context) (*llm.Reply, error) { return c.Conversation.Send(ctx, turn) })
}

type limitedChat struct {
	llm.Chat
	spending *Spending
	sent     int
}

func (c *limitedChat) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	return c.SendStream(ctx, turn, nil)
}

func (c *limitedChat) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	c.sent += size(turn)
	return c.spending.ask(ctx, c.sent, func(ctx context.Context) (*llm.Reply, error) { return c.Chat.SendStream(ctx, turn, onText) })
}

// size is about how many tokens these are, rather too many than too few.
func size(parts ...any) int {
	n := 0
	for _, p := range parts {
		b, _ := json.Marshal(p)
		n += len(b) / 3
	}
	return n
}

// ask sends one request, unless the launch may send no more, and each reply that broke off is counted before the model is asked again. One that names no tokens may be billed all the same, so it is counted like the dearest one so far, or by the about tokens that were sent. An answer with an error's status is not billed.
func (s *Spending) ask(ctx context.Context, about int, send func(context.Context) (*llm.Reply, error)) (*llm.Reply, error) {
	if err := s.Refuse(); err != nil {
		return nil, err
	}
	counted := 0
	count := func(broken []llm.TokenUsage) {
		for _, u := range broken {
			if counted++; u.Input > 0 {
				s.Add(u)
			} else {
				s.BrokeOff(about)
			}
		}
	}
	reply, err := send(llm.WithBeforeAgain(ctx, func(brokeOff error) error {
		count(llm.Broken(brokeOff))
		return s.Refuse()
	}))
	if err == nil {
		count(reply.Broken[min(counted, len(reply.Broken)):])
		if reply.Usage.Input == 0 && s.named() {
			// The API counts tokens, so this reply was cut off after its last word and before its count
			s.BrokeOff(about)
			return reply, nil
		}
		s.Add(reply.Usage)
		return reply, nil
	}
	broken := llm.Broken(err)
	count(broken[min(counted, len(broken)):])
	var refused *llm.StatusError
	if !llm.BrokeOff(err) && !errors.Is(err, ErrSpent) && (!errors.As(err, &refused) || refused.StatusCode < 400) {
		s.BrokeOff(about)
	}
	return reply, err
}

// named reports whether any reply so far said how many tokens it used.
func (s *Spending) named() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dearest > 0
}
