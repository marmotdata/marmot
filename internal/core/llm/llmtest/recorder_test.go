package llmtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// fill puts a marker of its own in every piece of text v can hold and returns them by where they are.
func fill(t *testing.T, v reflect.Value, where string, markers map[string]string) {
	t.Helper()
	mark := func() string {
		m := fmt.Sprintf("canary-%d-", len(markers))
		markers[where] = m
		return m
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(mark())
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(t, v.Field(i), where+"."+v.Type().Field(i).Name, markers)
			}
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			v.SetBytes([]byte(`{"a":["` + mark() + `"]}`))
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range 2 {
			fill(t, v.Index(i), fmt.Sprintf("%s[%d]", where, i), markers)
		}
	case reflect.Map:
		require.Equal(t, reflect.TypeFor[map[string]any](), v.Type())
		inner := mark()
		where += "(key)"
		v.Set(reflect.ValueOf(map[string]any{mark(): map[string]any{"enum": []string{inner}}}))
	case reflect.Bool, reflect.Int, reflect.Int64:
	default:
		t.Fatalf("%s is a %s, which this test does not fill", where, v.Kind())
	}
}

// Every text field of everything a model is sent, found by walking the types: a field added to one of them is covered the day it is added.
func TestTheRecorderKeepsEveryPartOfARequest(t *testing.T) {
	var sent struct {
		System string
		Tools  []llm.ToolDef
		Past   []llm.Exchange
		Turn   llm.Turn
	}
	markers := map[string]string{}
	fill(t, reflect.ValueOf(&sent).Elem(), "", markers)
	require.Greater(t, len(markers), 20)

	m := &Recorder{}
	chat, err := m.Seed("scope-canary", sent.System, sent.Tools, sent.Past)
	require.NoError(t, err)
	assert.Empty(t, m.Requests(), "opening a conversation sends nothing")
	_, err = chat.Send(context.Background(), sent.Turn)
	require.NoError(t, err)
	for where, marker := range markers {
		assert.NotEmpty(t, m.Find(marker), "the marker at %s is not found", where)
	}
	assert.NotEmpty(t, m.Find("scope-canary"))
	assert.Empty(t, m.Find("canary-none"))
}

// The places named one by one, as a proof about privacy reads them.
func TestFindSaysWhereAMarkerWasSent(t *testing.T) {
	const marker = "zx-canary"
	turn := llm.Turn{Text: "hello"}
	with := func(e llm.Exchange) []llm.Exchange { return []llm.Exchange{e} }
	for want, open := range map[string]func(m *Recorder) (llm.Conversation, llm.Turn, error){
		"System": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			return m.Start("about "+marker, nil), turn, nil
		},
		"Tools[0].Description": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			return m.Start("s", []llm.ToolDef{{Name: "t", Description: marker}}), turn, nil
		},
		"Tools[0].Schema[table][enum][0]": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			return m.Start("s", []llm.ToolDef{{Name: "t", Schema: map[string]any{"table": map[string]any{"enum": []string{marker}}}}}), turn, nil
		},
		"Turn.Text": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			return m.Start("s", nil), llm.Turn{Text: marker}, nil
		},
		"Turn.Results[0].Content": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			return m.Start("s", nil), llm.Turn{Results: []llm.ToolResult{{CallID: "1", Content: marker}}}, nil
		},
		"Stored": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			c, err := m.Chat("c", "s", nil, json.RawMessage(`[{"role":"user","content":"`+marker+`"}]`))
			return c, turn, err
		},
		"Past[0].Turn.Results[0].Content": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			c, err := m.Seed("c", "s", nil, with(llm.Exchange{Turn: llm.Turn{Results: []llm.ToolResult{{Content: marker}}}}))
			return c, turn, err
		},
		"Past[0].Reply.Text": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			c, err := m.Seed("c", "s", nil, with(llm.Exchange{Reply: llm.Reply{Text: marker}}))
			return c, turn, err
		},
		"Past[0].Reply.Calls[0].Input": func(m *Recorder) (llm.Conversation, llm.Turn, error) {
			c, err := m.Seed("c", "s", nil, with(llm.Exchange{Reply: llm.Reply{Calls: []llm.ToolCall{{Input: json.RawMessage(`{"q":"` + marker + `"}`)}}}}))
			return c, turn, err
		},
	} {
		t.Run(want, func(t *testing.T) {
			m := &Recorder{}
			c, say, err := open(m)
			require.NoError(t, err)
			_, err = c.Send(context.Background(), say)
			require.NoError(t, err)
			found := m.Find(marker)
			require.NotEmpty(t, found)
			assert.True(t, strings.HasPrefix(found[0], "request 1: "+want), "%v", found)
		})
	}
}

// A marker hides behind JSON's escapes, inside JSON written into text, as a number, and in input that is not JSON at all.
func TestFindReadsJSON(t *testing.T) {
	const marker = `O'Brien & "Söhne" <x>`
	escaped, err := json.Marshal(map[string]any{"rows": []any{[]any{marker, 4111111111111111}}})
	require.NoError(t, err)
	require.NotContains(t, string(escaped), marker)
	twice, err := json.Marshal(map[string]any{"body": string(escaped)})
	require.NoError(t, err)

	for name, turn := range map[string]llm.Turn{
		"escaped":     {Results: []llm.ToolResult{{Content: string(escaped)}}},
		"JSON inside": {Results: []llm.ToolResult{{Content: string(twice)}}},
		"JSON lines":  {Text: `{"a":1}` + "\n" + string(escaped)},
	} {
		m := &Recorder{}
		_, err := m.Start("s", nil).Send(context.Background(), turn)
		require.NoError(t, err)
		assert.NotEmpty(t, m.Find(marker), name)
		assert.NotEmpty(t, m.Find("4111111111111111"), name)
	}

	m := &Recorder{}
	c, err := m.Seed("c", "s", nil, []llm.Exchange{{Reply: llm.Reply{Calls: []llm.ToolCall{{Input: json.RawMessage(`{"q": zx-canary`)}}}}})
	require.NoError(t, err)
	_, err = c.Send(context.Background(), llm.Turn{Text: "go"})
	require.NoError(t, err)
	assert.NotEmpty(t, m.Find("zx-canary"), "input that is not JSON")
}

func TestALaterRequestHoldsTheOnesBeforeIt(t *testing.T) {
	m := &Recorder{Answer: Script(
		&llm.Reply{Text: "<think>hidden</think>said-canary", Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "look", Input: json.RawMessage(`{"q":"call-canary"}`)}}},
		errors.New("the server is down"),
		func(r Request) *llm.Reply {
			return &llm.Reply{Text: fmt.Sprintf("%d before", len(r.Past)), Stop: llm.StopEnd}
		},
	)}
	chat, err := m.Chat("c", "s", nil, nil)
	require.NoError(t, err)
	var shown string
	reply, err := chat.SendStream(context.Background(), llm.Turn{Text: "ask-canary"}, func(s string) { shown += s })
	require.NoError(t, err)
	assert.Equal(t, "said-canary", reply.Text)
	assert.Equal(t, "said-canary", shown)

	// A call that failed was sent all the same
	result := llm.Turn{Results: []llm.ToolResult{{CallID: "1", Content: "result-canary"}}}
	_, err = chat.Send(context.Background(), result)
	require.Error(t, err)
	assert.Equal(t, []string{"request 2: Turn.Results[0].Content"}, m.Find("result-canary"))

	result.Results[0].Content = "shortened"
	assert.NotEmpty(t, m.Find("result-canary"), "a change made later hides nothing")

	reply, err = chat.Send(context.Background(), result)
	require.NoError(t, err)
	assert.Equal(t, "1 before", reply.Text)
	for _, marker := range []string{"ask-canary", "said-canary", "call-canary"} {
		assert.NotEmpty(t, m.Requests()[2].Find(marker), marker)
	}
	_, err = chat.Send(context.Background(), llm.Turn{Text: "more"})
	require.ErrorContains(t, err, "script exhausted")
}

// A result trimmed before it was ever sent did not reach the model, and one opened from storage did.
func TestAStoredConversationIsRecorded(t *testing.T) {
	local, external := &Recorder{Protocol: "a"}, &Recorder{Protocol: "a"}
	chat, err := local.Seed("c", "s", nil, []llm.Exchange{{Turn: llm.Turn{Text: "ask"}, Reply: llm.Reply{Calls: []llm.ToolCall{{ID: "1", Name: "look"}}}}})
	require.NoError(t, err)
	_, err = chat.Send(context.Background(), llm.Turn{Results: []llm.ToolResult{{CallID: "1", Content: "long-canary kept-canary"}}})
	require.NoError(t, err)
	history, err := chat.History()
	require.NoError(t, err)

	moved, err := external.Chat("c", "s", nil, history)
	require.NoError(t, err)
	moved.TrimResults(func(r llm.PastResult) (string, bool) {
		assert.Equal(t, llm.PastResult{CallID: "1", Tool: "look", Content: "long-canary kept-canary"}, r)
		return "kept-canary", true
	})
	_, err = moved.Send(context.Background(), llm.Turn{Text: "and?"})
	require.NoError(t, err)
	assert.Empty(t, external.Find("long-canary"))
	assert.Equal(t, []string{"request 1: Past[1].Turn.Results[0].Content"}, external.Find("kept-canary"))
	assert.NotEmpty(t, local.Find("long-canary"))

	_, err = (&Recorder{Protocol: "b"}).Chat("c", "s", nil, history)
	require.ErrorIs(t, err, llm.ErrForeignHistory)
}

func TestTheRecorderServesManyAtOnce(t *testing.T) {
	m := &Recorder{ModelName: "local"}
	assert.Equal(t, "local", m.Name())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			c := m.Start("s", nil)
			_, _ = c.Send(context.Background(), llm.Turn{Text: fmt.Sprintf("one-%d;", i)})
			_, _ = c.Send(context.Background(), llm.Turn{Text: "two"})
		})
	}
	wg.Wait()
	assert.Len(t, m.Requests(), 40)
	for i := range 20 {
		assert.Len(t, m.Find(fmt.Sprintf("one-%d;", i)), 2, "only its own conversation repeats it")
	}
}
