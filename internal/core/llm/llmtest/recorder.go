package llmtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Recorder is a model that keeps every request whole, to prove what did or did not reach it: each one holds everything a real server would have been sent, so also the turns, replies and results of the requests before it. Find looks for a marker in all of it. It serves any number of conversations at once.
type Recorder struct {
	// ModelName is what Name returns; empty is "recorder".
	ModelName string
	// Protocol names the form its histories are stored in. One stored under another protocol is refused with llm.ErrForeignHistory, as the real clients do. A history no Recorder wrote is taken as it is and recorded.
	Protocol string
	// Answer gives the reply to a request, which is recorded first, so a failed call counts as sent. Nil answers "Done." to everything. See Script.
	Answer func(Request) (*llm.Reply, error)

	mu       sync.Mutex
	requests []Request
}

// Request is everything one call to a model sends.
type Request struct {
	Scope  string
	System string
	Tools  []llm.ToolDef
	// Stored is a history the conversation was opened with that no Recorder wrote.
	Stored json.RawMessage
	// Past is what was said before, oldest first: a history a Recorder stored, or what another model did (Seed), then this conversation's own exchanges, with results as TrimResults left them.
	Past []llm.Exchange
	// Turn is what is said now.
	Turn llm.Turn

	// texts is every piece of text in it, read when it was sent, so nothing a caller changes later can hide what was
	texts []located
}

type located struct{ where, text string }

var _ llm.SeededModel = (*Recorder)(nil)

// Script answers requests in order. Each entry is a *llm.Reply, an error, or a func(Request) *llm.Reply; past the last one every call fails.
func Script(replies ...any) func(Request) (*llm.Reply, error) {
	var mu sync.Mutex
	next := 0
	return func(req Request) (*llm.Reply, error) {
		mu.Lock()
		defer mu.Unlock()
		if next >= len(replies) {
			return nil, errors.New("script exhausted")
		}
		next++
		switch r := replies[next-1].(type) {
		case *llm.Reply:
			return r, nil
		case error:
			return nil, r
		case func(Request) *llm.Reply:
			return r(req), nil
		}
		panic(fmt.Sprintf("bad script entry %T", replies[next-1]))
	}
}

// Requests are those sent so far, in order.
func (m *Recorder) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

// Find is every place marker was sent, such as "request 2: Turn.Results[0].Content", and empty when it never was. An empty marker is found everywhere.
func (m *Recorder) Find(marker string) []string {
	var out []string
	for i, r := range m.Requests() {
		for _, where := range r.Find(marker) {
			out = append(out, fmt.Sprintf("request %d: %s", i+1, where))
		}
	}
	return out
}

// Find is every place in the request that holds marker. JSON is searched as written and as read, at any depth, so a marker with a character that JSON escapes is found too.
func (r Request) Find(marker string) []string {
	var out []string
	for _, l := range r.texts {
		if strings.Contains(l.text, marker) && !slices.Contains(out, l.where) {
			out = append(out, l.where)
		}
	}
	return out
}

// Name implements llm.Model.
func (m *Recorder) Name() string {
	if m.ModelName == "" {
		return "recorder"
	}
	return m.ModelName
}

// Start implements llm.Model.
func (m *Recorder) Start(system string, tools []llm.ToolDef) llm.Conversation {
	return &recorded{model: m, system: system, tools: tools}
}

// recordedHistory is how a Recorder stores a conversation.
type recordedHistory struct {
	Recorder *string         `json:"recorder"`
	Stored   json.RawMessage `json:"stored,omitempty"`
	Past     []llm.Exchange  `json:"past"`
}

// Chat implements llm.ChatModel.
func (m *Recorder) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c := &recorded{model: m, scope: scope, system: system, tools: tools}
	if len(bytes.TrimSpace(history)) == 0 {
		return c, nil
	}
	var stored recordedHistory
	if json.Unmarshal(history, &stored) != nil || stored.Recorder == nil {
		c.stored = bytes.Clone(history)
		return c, nil
	}
	if *stored.Recorder != m.Protocol {
		return nil, llm.ErrForeignHistory
	}
	c.stored, c.past = stored.Stored, stored.Past
	return c, nil
}

// Seed implements llm.SeededModel. past is kept as it was given, ids and all.
func (m *Recorder) Seed(scope, system string, tools []llm.ToolDef, past []llm.Exchange) (llm.Chat, error) {
	return &recorded{model: m, scope: scope, system: system, tools: tools, past: cloneExchanges(past)}, nil
}

type recorded struct {
	model         *Recorder
	scope, system string
	tools         []llm.ToolDef
	stored        json.RawMessage
	past          []llm.Exchange
}

// Send implements llm.Conversation.
func (c *recorded) Send(_ context.Context, turn llm.Turn) (*llm.Reply, error) {
	turn = cloneTurn(turn)
	req := Request{Scope: c.scope, System: c.system, Tools: slices.Clone(c.tools), Stored: c.stored, Past: cloneExchanges(c.past), Turn: turn}
	req.texts = textsIn(req)

	c.model.mu.Lock()
	c.model.requests = append(c.model.requests, req)
	c.model.mu.Unlock()

	reply := &llm.Reply{Text: "Done.", Stop: llm.StopEnd}
	if c.model.Answer != nil {
		var err error
		if reply, err = c.model.Answer(req); err != nil {
			return nil, err
		}
		if reply == nil {
			return nil, errors.New("the recorder was given no reply")
		}
		reply = answer(reply)
	}
	c.past = append(c.past, cloneExchanges([]llm.Exchange{{Turn: turn, Reply: *reply}})...)
	return reply, nil
}

// SendStream implements llm.Chat, streaming the reply's text in one piece.
func (c *recorded) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	r, err := c.Send(ctx, turn)
	if err == nil && r.Text != "" && onText != nil {
		onText(r.Text)
	}
	return r, err
}

// History implements llm.Chat.
func (c *recorded) History() (json.RawMessage, error) {
	raw, err := json.Marshal(recordedHistory{Recorder: &c.model.Protocol, Stored: c.stored, Past: c.past})
	if err != nil {
		return nil, fmt.Errorf("writing the conversation: %w", err)
	}
	return raw, nil
}

// TrimResults implements llm.Chat. A history no Recorder wrote is left as it is.
func (c *recorded) TrimResults(trim func(llm.PastResult) (string, bool)) {
	age := 0
	for i := len(c.past) - 1; i >= 0; i-- {
		results := c.past[i].Turn.Results
		for j, r := range results {
			tool := ""
			if i > 0 {
				for _, call := range c.past[i-1].Reply.Calls {
					if call.ID == r.CallID {
						tool = call.Name
					}
				}
			}
			if content, change := trim(llm.PastResult{CallID: r.CallID, Tool: tool, Content: r.Content, IsError: r.IsError, Age: age}); change {
				results[j].Content = content
			}
		}
		if len(results) > 0 {
			age++
		}
	}
}

func cloneTurn(t llm.Turn) llm.Turn {
	t.Results = slices.Clone(t.Results)
	return t
}

func cloneExchanges(in []llm.Exchange) []llm.Exchange {
	out := slices.Clone(in)
	for i := range out {
		out[i].Turn = cloneTurn(out[i].Turn)
		out[i].Reply.Calls = slices.Clone(out[i].Reply.Calls)
		for j := range out[i].Reply.Calls {
			out[i].Reply.Calls[j].Input = bytes.Clone(out[i].Reply.Calls[j].Input)
		}
	}
	return out
}

// textsIn is every piece of text in v with where it is. It walks the types as they are, so a field added to one of them later is read without a change here.
func textsIn(v any) []located {
	var out []located
	walk(reflect.ValueOf(v), "", &out)
	return out
}

var bytesType = reflect.TypeFor[[]byte]()

func walk(v reflect.Value, where string, out *[]located) {
	switch v.Kind() {
	case reflect.Invalid:
	case reflect.String:
		addText(v.String(), where, out)
	case reflect.Interface, reflect.Pointer:
		walk(v.Elem(), where, out)
	case reflect.Struct:
		for i := range v.NumField() {
			name := v.Type().Field(i).Name
			if v.Type() == reflect.TypeFor[Request]() && name == "texts" {
				continue
			}
			walk(v.Field(i), strings.TrimPrefix(where+"."+name, "."), out)
		}
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().ConvertibleTo(bytesType) {
			addText(string(v.Bytes()), where, out)
			return
		}
		for i := range v.Len() {
			walk(v.Index(i), fmt.Sprintf("%s[%d]", where, i), out)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			at := fmt.Sprintf("%s[%v]", where, it.Key())
			walk(it.Key(), at, out)
			walk(it.Value(), at, out)
		}
	case reflect.Bool:
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		addText(strconv.FormatInt(v.Int(), 10), where, out)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		addText(strconv.FormatUint(v.Uint(), 10), where, out)
	case reflect.Float32, reflect.Float64:
		addText(strconv.FormatFloat(v.Float(), 'f', -1, 64), where, out)
	default:
		// Nothing a model is sent has another kind; one that did must not go by unread
		panic(fmt.Sprintf("the recorder cannot read a %s at %s", v.Kind(), where))
	}
}

// addText adds s and, when s is a JSON object, list or string, what is in it.
func addText(s, where string, out *[]located) {
	*out = append(*out, located{where: where, text: s})
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || !strings.ContainsRune(`{["`, rune(trimmed[0])) {
		return
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	for {
		var v any
		if dec.Decode(&v) != nil {
			return
		}
		walk(reflect.ValueOf(v), where, out)
	}
}
