package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// providerAPI stands in for a provider's own address and answers as its documentation says: refuses says why it turns a request down, with the status.
type providerAPI struct {
	t       *testing.T
	host    string
	refuses func(body map[string]any) (int, string)
	replies []func(w http.ResponseWriter)
	bodies  []map[string]any
}

type answerWriter struct {
	header http.Header
	status int
	bytes.Buffer
}

func (w *answerWriter) Header() http.Header    { return w.header }
func (w *answerWriter) WriteHeader(status int) { w.status = status }

func (p *providerAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	assert.Equal(p.t, p.host, r.URL.Host)
	assert.True(p.t, strings.HasSuffix(r.URL.Path, "/chat/completions"), r.URL.Path)
	var body map[string]any
	require.NoError(p.t, json.NewDecoder(r.Body).Decode(&body))
	p.bodies = append(p.bodies, body)
	w := &answerWriter{header: http.Header{}, status: http.StatusOK}
	if status, why := p.refuses(body); status != 0 {
		statusReply(status, nil, why)(w)
	} else {
		require.NotEmpty(p.t, p.replies)
		p.replies[0](w)
		p.replies = p.replies[1:]
	}
	return &http.Response{StatusCode: w.status, Header: w.header, Body: io.NopCloser(&w.Buffer), Request: r}, nil
}

func atProvider(t *testing.T, base, host string, refuses func(map[string]any) (int, string), replies ...func(http.ResponseWriter)) (ChatModel, *providerAPI) {
	t.Helper()
	api := &providerAPI{t: t, host: host, refuses: refuses, replies: replies}
	m, err := NewOpenAIModel(OpenAIConfig{BaseURL: base, APIKey: "k", Model: "kelp-large", HTTPClient: &http.Client{Transport: api}})
	require.NoError(t, err)
	return m, api
}

// talk sends each turn in a conversation opened anew from what was stored, as chat does, and returns the replies, the text that was shown and what is stored at the end.
func talk(t *testing.T, m ChatModel, history json.RawMessage, stream bool, turns ...Turn) (replies []*Reply, shown string, stored json.RawMessage) {
	t.Helper()
	for i, turn := range turns {
		c, err := m.Chat("c", "s", []ToolDef{searchTool}, history)
		require.NoError(t, err)
		if i > 0 {
			// What is cut to fit keeps what came with the calls
			c.TrimResults(func(PastResult) (string, bool) { return "shortened", true })
		}
		var reply *Reply
		if stream {
			reply, err = c.SendStream(t.Context(), turn, func(s string) { shown += s })
		} else {
			reply, err = c.Send(t.Context(), turn)
		}
		require.NoError(t, err)
		replies = append(replies, reply)
		history, err = c.History()
		require.NoError(t, err)
	}
	return replies, shown, history
}

func messagesOf(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range body["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

const skipSignature = "skip_thought_signature_validator"

func signatureOf(call any) string {
	extra, _ := call.(map[string]any)["extra_content"].(map[string]any)
	google, _ := extra["google"].(map[string]any)
	s, _ := google["thought_signature"].(string)
	return s
}

// geminiRefuses is Gemini's rule: since the last message of a user, the first call of each step has the signature it was given, or the one its documentation has for calls of other models.
func geminiRefuses(given ...string) func(map[string]any) (int, string) {
	return func(body map[string]any) (int, string) {
		messages := messagesOf(body)
		for i := len(messages) - 1; i >= 0 && messages[i]["role"] != "user"; i-- {
			calls, _ := messages[i]["tool_calls"].([]any)
			if len(calls) == 0 {
				continue
			}
			if s := signatureOf(calls[0]); s != skipSignature && !slices.Contains(given, s) {
				return 400, fmt.Sprintf("{\"error\":{\"code\":400,\"message\":\"Function call `search` in the `%d.` content block is missing a `thought_signature`.\",\"status\":\"INVALID_ARGUMENT\"}}", i)
			}
		}
		return 0, ""
	}
}

const geminiBase = "https://generativelanguage.googleapis.com/v1beta/openai/"

func signedCall(id, signature string) string {
	extra := ""
	if signature != "" {
		extra = `"extra_content":{"google":{"thought_signature":"` + signature + `"}},`
	}
	return `{` + extra + `"function":{"arguments":"{\"query\":\"orders\"}","name":"search"},"id":"` + id + `","type":"function"}`
}

func both(stream bool, message string, finish string) func(http.ResponseWriter) {
	const usage = `,"usage":{"prompt_tokens":10,"completion_tokens":5}}`
	if stream {
		return streamReply(`{"choices":[{"index":0,"delta":`+message+`}]}`, `{"choices":[{"index":0,"delta":{},"finish_reason":"`+finish+`"}]`+usage)
	}
	return jsonReply(`{"choices":[{"message":` + message + `,"finish_reason":"` + finish + `"}]` + usage)
}

func TestGeminiIsGivenBackItsSignatures(t *testing.T) {
	for _, stream := range []bool{false, true} {
		m, api := atProvider(t, geminiBase, geminiHost, geminiRefuses("sig+A/==", "sig<B>"),
			both(stream, `{"role":"assistant","tool_calls":[`+signedCall("a", "sig+A/==")+`,`+signedCall("b", "")+`]}`, "tool_calls"),
			both(stream, `{"role":"assistant","tool_calls":[`+signedCall("c", "sig<B>")+`]}`, "stop"),
			both(stream, `{"role":"assistant","content":"Two.","extra_content":{"google":{"thought_signature":"last"}}}`, "stop"),
			both(stream, `{"role":"assistant","content":"Yes."}`, "stop"))
		replies, _, stored := talk(t, m, nil, stream, Turn{Text: "How many?"},
			Turn{Results: []ToolResult{{CallID: "a", Content: "x"}, {CallID: "b", Content: "y"}}}, result("c"), Turn{Text: "Sure?"})
		require.Len(t, replies[0].Calls, 2, "calls without an index are calls of their own")
		require.Len(t, api.bodies, 4, "nothing was refused")
		sent := messagesOf(api.bodies[2])
		first := sent[2]["tool_calls"].([]any)
		assert.Equal(t, "sig+A/==", signatureOf(first[0]))
		assert.NotContains(t, first[1], "extra_content", "a call that came without one stays without")
		assert.Equal(t, "sig<B>", signatureOf(sent[5]["tool_calls"].([]any)[0]))
		assert.Contains(t, asJSON(t, messagesOf(api.bodies[3])[7]), `"thought_signature":"last"`)
		assert.NotContains(t, asJSON(t, replies), "sig")

		// Another model reads the same conversation without them, and so does another connection to the same one
		for _, cfg := range []OpenAIConfig{{Model: "other"}, {Model: "kelp-large", Connection: "another"}} {
			other, f := newFakeOpenAI(t, cfg, both(false, `{"content":"Yes."}`, "stop"))
			_, _, after := talk(t, other, stored, false, Turn{Text: "Really?"})
			for _, s := range []string{asJSON(t, f.bodies), string(after)} {
				assert.NotContains(t, s, "extra_content")
				assert.NotContains(t, s, "thought_signature")
			}
		}
	}
}

func TestGeminiTakesCallsAnotherModelMade(t *testing.T) {
	theirs := []Exchange{{Turn: Turn{Text: "How many?"}, Reply: Reply{Calls: []ToolCall{{ID: "x", Name: "search", Input: json.RawMessage(`{}`)}, {ID: "y", Name: "search", Input: json.RawMessage(`{}`)}}}}}
	m, api := atProvider(t, geminiBase, geminiHost, geminiRefuses(), both(false, `{"content":"Two."}`, "stop"), both(false, `{"content":"Yes."}`, "stop"))
	c, err := m.(SeededModel).Seed("c", "s", []ToolDef{searchTool}, theirs)
	require.NoError(t, err)
	_, err = c.Send(t.Context(), Turn{Results: []ToolResult{{CallID: "x", Content: "1"}, {CallID: "y", Content: "2"}}})
	require.NoError(t, err)
	require.Len(t, api.bodies, 1)
	calls := messagesOf(api.bodies[0])[2]["tool_calls"].([]any)
	assert.Equal(t, skipSignature, signatureOf(calls[0]))
	assert.NotContains(t, calls[1], "extra_content")
	stored, err := c.History()
	require.NoError(t, err)
	assert.NotContains(t, string(stored), skipSignature, "it is Marmot's, not the model's")

	_, err = c.Send(t.Context(), Turn{Text: "Sure?"})
	require.NoError(t, err)
	assert.NotContains(t, asJSON(t, api.bodies[1]), "extra_content", "an earlier turn needs none")
}

// mistralFields are the fields its OpenAPI specification allows; each of these objects says additionalProperties: false.
var mistralFields = map[string][]string{
	"request":   {"model", "messages", "tools", "max_tokens", "reasoning_effort", "stream", "tool_choice", "parallel_tool_calls"},
	"system":    {"role", "content"},
	"user":      {"role", "content"},
	"assistant": {"role", "content", "tool_calls", "prefix"},
	"tool":      {"role", "content", "tool_call_id", "name"},
	"call":      {"type", "function", "index", "id"},
	"text":      {"type", "text"},
	"thinking":  {"type", "thinking", "signature", "closed"},
}

func mistralRefuses(body map[string]any) (int, string) {
	extra := func(kind string, object map[string]any) string {
		for key := range object {
			if !slices.Contains(mistralFields[kind], key) {
				return kind + "." + key
			}
		}
		return ""
	}
	wrong := []string{extra("request", body)}
	last := ""
	for _, m := range messagesOf(body) {
		role := m["role"].(string)
		wrong = append(wrong, extra(role, m))
		if last == "tool" && role == "user" {
			wrong = append(wrong, "user after tool")
		}
		last = role
		calls, _ := m["tool_calls"].([]any)
		for _, c := range calls {
			wrong = append(wrong, extra("call", c.(map[string]any)))
		}
		parts, _ := m["content"].([]any)
		for _, p := range parts {
			part := p.(map[string]any)
			wrong = append(wrong, extra(part["type"].(string), part))
		}
	}
	for _, w := range wrong {
		if w != "" {
			return 422, `{"detail":[{"type":"extra_forbidden","loc":["body","` + w + `"],"msg":"Extra inputs are not permitted"}]}`
		}
	}
	return 0, ""
}

const (
	mistralThinks = `{"type":"thinking","thinking":[{"type":"text","text":"I should search."}]}`
	mistralCall   = `"tool_calls":[{"function":{"name":"search","arguments":"{}"},"id":"D681PevKs","type":"function","index":0}]`
)

func TestMistralThinksInPartsAndIsGivenThemBack(t *testing.T) {
	for _, stream := range []bool{false, true} {
		replies := []func(http.ResponseWriter){
			jsonReply(`{"choices":[{"message":{"role":"assistant","content":[` + mistralThinks + `,{"type":"text","text":"Looking."}],` + mistralCall + `},"finish_reason":"tool_calls"}]}`),
			both(false, `{"content":[{"type":"thinking","thinking":[{"type":"text","text":"It says two."}]},{"type":"text","text":"Two "},{"type":"reference","reference_ids":[1]},{"type":"text","text":"orders."}]}`, "stop"),
			both(false, `{"content":"Yes."}`, "stop"),
		}
		if stream {
			// Thinking, then a list with the end of it and the first of the answer, then plain text
			replies = []func(http.ResponseWriter){
				streamReply(
					`{"choices":[{"delta":{"role":"assistant","content":""}}]}`,
					`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"I should "}]}]}}]}`,
					`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"search."}]},{"type":"text","text":"Look"}]}}]}`,
					`{"choices":[{"delta":{"content":"ing."}}]}`,
					`{"choices":[{"delta":{"content":"",`+mistralCall+`},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`),
				streamReply(
					`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"It says two."}]},{"type":"text","text":"Two "}]}}]}`,
					`{"choices":[{"delta":{"content":[{"type":"reference","reference_ids":[1]}]}}]}`,
					`{"choices":[{"delta":{"content":"orders."},"finish_reason":"stop"}]}`),
				both(true, `{"content":"Yes."}`, "stop"),
			}
		}
		m, api := atProvider(t, "https://api.mistral.ai/v1", "api.mistral.ai", func(b map[string]any) (int, string) {
			// The reference is allowed there too, and not what this looks at
			return mistralRefuses(json2(t, strings.ReplaceAll(asJSON(t, b), `{"reference_ids":[1],"type":"reference"}`, `{"type":"text","text":""}`)))
		}, replies...)
		got, shown, stored := talk(t, m, nil, stream, Turn{Text: "How many?"}, result("D681PevKs"), Turn{Text: "Sure?"})
		require.Len(t, api.bodies, 3, "nothing was refused")
		assert.Equal(t, "Looking.", got[0].Text)
		assert.Equal(t, "Two orders.", got[1].Text)
		if stream {
			assert.Equal(t, "Looking.Two orders.Yes.", shown)
			assert.EqualValues(t, 10, got[0].Usage.Input)
		}
		assert.NotContains(t, asJSON(t, got), "should")
		sent := messagesOf(api.bodies[2])
		assert.JSONEq(t, `[`+mistralThinks+`,{"type":"text","text":"Looking."}]`, asJSON(t, sent[2]["content"]))
		assert.Contains(t, asJSON(t, sent[4]["content"]), `It says two.`)

		other, f := newFakeOpenAI(t, OpenAIConfig{}, both(false, `{"content":"Yes."}`, "stop"))
		_, _, after := talk(t, other, stored, false, Turn{Text: "Really?"})
		assert.Equal(t, "Looking.", messagesOf(f.bodies[0])[2]["content"])
		assert.Equal(t, "Two orders.", messagesOf(f.bodies[0])[4]["content"])
		assert.NotContains(t, string(after), "should search")
	}
}

func json2(t *testing.T, s string) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(s), &out))
	return out
}

func TestMistralGetsNoOrderItsGuideDoesNotShow(t *testing.T) {
	call := `{"content":null,` + mistralCall + `}`
	m, api := atProvider(t, "https://api.mistral.ai/v1", "api.mistral.ai", mistralRefuses, both(false, call, "tool_calls"), both(false, `{"content":"Two."}`, "stop"))
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	_, err = c.Send(t.Context(), Turn{Text: "How many?"})
	require.NoError(t, err)
	_, err = c.Send(t.Context(), Turn{Results: result("D681PevKs").Results, Text: "And hurry."})
	require.NoError(t, err)
	require.Len(t, api.bodies, 2)
}

func TestXAIAnswersOverChatCompletions(t *testing.T) {
	for _, stream := range []bool{false, true} {
		m, api := atProvider(t, "https://api.grok.com/v1", "api.grok.com", func(map[string]any) (int, string) { return 0, "" },
			both(stream, `{"role":"assistant","content":"","reasoning_content":"I should search.","tool_calls":[{"id":"a","type":"function","function":{"name":"search","arguments":"{}"}}]}`, "tool_calls"),
			both(stream, `{"role":"assistant","content":"Two.","reasoning_content":"It says two.","refusal":null}`, "stop"))
		got, _, stored := talk(t, m, nil, stream, Turn{Text: "How many?"}, result("a"))
		require.Len(t, got[0].Calls, 1)
		assert.Equal(t, "Two.", got[1].Text)
		for _, s := range []string{asJSON(t, got), string(stored), asJSON(t, api.bodies)} {
			assert.NotContains(t, s, "I should", "it is not asked back")
		}
	}
}

func TestReasoningDetailsGoBackAsTheyCame(t *testing.T) {
	const whole = `[{"type":"reasoning.text","text":"I should search.","index":0,"format":"f","signature":"s1"},{"type":"reasoning.encrypted","data":"QUJD","index":1},{"type":"reasoning.encrypted","data":"REVG","index":2}]`
	call := `"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"search","arguments":"{}"}}]`
	for _, stream := range []bool{false, true} {
		first := jsonReply(`{"choices":[{"message":{"content":"","reasoning":"I should search.","reasoning_details":` + whole + `,` + call + `},"finish_reason":"tool_calls"}]}`)
		if stream {
			first = streamReply(
				`{"choices":[{"delta":{"reasoning":"I should ","reasoning_details":[{"type":"reasoning.text","text":"I should ","index":0,"format":"f"}]}}]}`,
				`{"choices":[{"delta":{"reasoning":"search.","reasoning_details":[{"type":"reasoning.text","text":"search.","index":0,"format":"f","signature":null}]}}]}`,
				`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","signature":"s1","index":0}]}}]}`,
				`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.encrypted","data":"QUJD","index":1},{"type":"reasoning.encrypted","data":"REVG","index":2}]}}]}`,
				`{"choices":[{"delta":{`+call+`},"finish_reason":"tool_calls"}]}`)
		}
		m, f := newFakeOpenAI(t, OpenAIConfig{}, first, both(stream, `{"content":"Two."}`, "stop"))
		got, _, _ := talk(t, m, nil, stream, Turn{Text: "How many?"}, result("a"))
		assert.NotContains(t, asJSON(t, got), "I should")
		sent := messagesOf(f.bodies[1])[2]
		assert.JSONEq(t, whole, asJSON(t, sent["reasoning_details"]))
		assert.NotContains(t, sent, "reasoning", "one of the two is enough")
	}
}

func TestWhatAServerRefusesOfItsOwnIsLeftOut(t *testing.T) {
	m, f := newFakeOpenAI(t, OpenAIConfig{},
		both(false, `{"tool_calls":[`+signedCall("a", "odd")+`]}`, "tool_calls"),
		statusReply(422, nil, `{"error":"Extra inputs are not permitted"}`), both(false, `{"content":"Two."}`, "stop"))
	_, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"}, result("a"))
	require.Len(t, f.bodies, 3)
	assert.Contains(t, asJSON(t, f.bodies[1]), "odd")
	assert.NotContains(t, asJSON(t, f.bodies[2]), "odd")
	assert.NotContains(t, string(stored), "odd", "nor tried again")
}

func TestWhatAProviderAddsIsBounded(t *testing.T) {
	big := strings.Repeat("s", maxCarried/2+1)
	for name, second := range map[string]string{"one too long": strings.Repeat("s", maxCarried+1), "together too long": big, "what no database keeps": `a\u0000b`} {
		t.Run(name, func(t *testing.T) {
			m, f := newFakeOpenAI(t, OpenAIConfig{},
				both(false, `{"tool_calls":[`+signedCall("a", big)+`]}`, "tool_calls"),
				both(false, `{"tool_calls":[`+signedCall("b", second)+`]}`, "tool_calls"),
				both(false, `{"content":"Two."}`, "stop"))
			_, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"}, result("a"), result("b"))
			assert.Less(t, len(stored), maxCarried+2_000)
			assert.NotContains(t, string(stored), `\u0000`)
			assert.Len(t, messagesOf(f.bodies[2]), 6, "the messages all stay")
		})
	}
}

func TestParallelCallsUnderOneIndexStayApart(t *testing.T) {
	m, _ := newFakeOpenAI(t, OpenAIConfig{}, streamReply(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"search","arguments":"{\"query\":\"x\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","type":"function","function":{"name":"search","arguments":"{\"query\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"y\"}"}}]},"finish_reason":"tool_calls"}]}`))
	reply, err := m.Start("s", []ToolDef{searchTool}).(Chat).SendStream(t.Context(), Turn{Text: "How many?"}, nil)
	require.NoError(t, err)
	require.Len(t, reply.Calls, 2)
	assert.JSONEq(t, `{"query":"x"}`, string(reply.Calls[0].Input))
	assert.JSONEq(t, `{"query":"y"}`, string(reply.Calls[1].Input))
}

func TestAWithheldResultTakesTheThoughtsAfterItAlong(t *testing.T) {
	m, api := atProvider(t, "https://api.mistral.ai/v1", "api.mistral.ai", mistralRefuses,
		both(false, `{"content":[`+mistralThinks+`],`+mistralCall+`}`, "tool_calls"),
		both(false, `{"content":[{"type":"thinking","thinking":[{"type":"text","text":"Ada earns 5."}]},{"type":"text","text":"Done."}]}`, "stop"),
		both(false, `{"content":"Yes."}`, "stop"))
	_, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"}, result("D681PevKs"))
	require.Contains(t, string(stored), "Ada earns")
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, stored)
	require.NoError(t, err)
	c.TrimResults(func(PastResult) (string, bool) { return Withheld, true })
	_, err = c.Send(t.Context(), Turn{Text: "Sure?"})
	require.NoError(t, err)
	assert.NotContains(t, asJSON(t, api.bodies[2]), "Ada earns")
	assert.Contains(t, asJSON(t, api.bodies[2]), "I should search.", "what came before it stays")
}

func TestWhatNoDatabaseKeepsIsLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		extra string
		kept  bool
	}{
		"a NUL in a name":          {`"odd\u0000field":"kelp"`, false},
		"a NUL below it":           {`"odd":{"a\u0000":"kelp"}`, false},
		"half a pair":              {`"odd":"kelp\ud800"`, false},
		"half a pair after a mark": {`"odd":"kelp\\ud83d\udc00"`, false},
		"halves apart":             {`"odd":"kelp\ud83d\\\udc00"`, false},
		"not UTF-8":                {"\"odd\":\"kelp\xff\"", false},
		"a number too large":       {`"odd":["kelp",1e999999]`, false},
		"a number too small":       {`"odd":["kelp",1e-99999]`, false},
		"a number too long":        {`"odd":["kelp",` + strings.Repeat("1", 200_000) + `]`, false},
		"a pair":                   {`"odd":"kelp\ud83d\udc00"`, true},
		"a mark before a u":        {`"odd":"kelp\\u0000 \\ud800"`, true},
		"plain values":             {`"odd":{"kelp":[1,-2.5e-7,true,null,"é"]}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newFakeOpenAI(t, OpenAIConfig{}, both(false, `{"tool_calls":[{`+tc.extra+`,"id":"a","type":"function","function":{"name":"search","arguments":"{}"}}]}`, "tool_calls"))
			replies, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"})
			require.Len(t, replies[0].Calls, 1)
			assert.Equal(t, tc.kept, bytes.Contains(stored, []byte("kelp")))
		})
	}
}

func TestAStreamsPartsAreBoundedToo(t *testing.T) {
	part := `{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"` + strings.Repeat("kelp", 256<<10) + `"}]}]}}]}`
	var said []string
	for range 12 {
		said = append(said, part)
	}
	said = append(said, `{"choices":[{"delta":{"content":"Two."},"finish_reason":"stop"}]}`)
	var parts streamedParts
	for _, s := range said {
		var chunk struct {
			Choices []struct{ Delta openAIChoiceMessage }
		}
		require.NoError(t, json.Unmarshal([]byte(s), &chunk))
		require.NoError(t, parts.add(chunk.Choices[0].Delta))
		assert.LessOrEqual(t, carried{Parts: parts.content}.size(), maxPieces+2<<20, "nothing piles up that is not kept anyway")
	}
	assert.Zero(t, parts.carried().size())

	m, _ := newFakeOpenAI(t, OpenAIConfig{}, streamReply(said...))
	replies, shown, stored := talk(t, m, nil, true, Turn{Text: "How many?"})
	assert.Equal(t, "Two.", replies[0].Text)
	assert.Equal(t, "Two.", shown)
	assert.Less(t, len(stored), 1000)
}

func TestNestedThinkingIsNotJoinedAllTheWayDown(t *testing.T) {
	const deep = 3000
	nested := `{"type":"text","text":"end"}`
	for range deep {
		nested = `{"type":"thinking","thinking":[` + nested + `,{"type":"thinking","thinking":[]}]}`
	}
	pieces := []json.RawMessage{json.RawMessage(nested), json.RawMessage(`{"type":"thinking","thinking":[]}`)}
	joined := joinBlocks(pieces)
	require.Len(t, joined, 1)
	assert.Equal(t, deep, bytes.Count(joined[0], []byte(`,{"type":"thinking","thinking":[]}`)), "only what the pieces themselves hold is put together")
}

func TestAnotherConnectionToDeepSeekIsNotGivenWhatItThought(t *testing.T) {
	m, _ := newDeepSeek(t, deepSeekCall, deepSeekSays)
	_, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"}, result("a"))
	require.Contains(t, string(stored), "should search")
	for _, cfg := range []OpenAIConfig{{Model: "deepseek-flash", Connection: "another"}, {Model: "deepseek-pro"}} {
		api := &deepSeekAPI{t: t, replies: []string{deepSeekAgain}}
		cfg.BaseURL, cfg.HTTPClient = "https://api.deepseek.com/v1", &http.Client{Transport: api}
		other, err := NewOpenAIModel(cfg)
		require.NoError(t, err)
		replies, _, after := talk(t, other, stored, false, Turn{Text: "Sure?"})
		assert.Equal(t, "Yes.", replies[0].Text)
		require.Len(t, api.bodies, 1, "nothing was refused")
		for _, s := range []string{asJSON(t, api.bodies), string(after)} {
			assert.NotContains(t, s, "should search")
			assert.NotContains(t, s, "It says two")
		}
	}
}

func TestAWithheldResultTakesWhatDeepSeekThoughtAfterItAlong(t *testing.T) {
	second := strings.ReplaceAll(strings.ReplaceAll(deepSeekCall, `"id":"a"`, `"id":"b"`), "I should search.", "Ada earns 5, so look on.")
	m, api := newDeepSeek(t, deepSeekCall, second, `{"content":"Two.","reasoning_content":"It says two, and Ada earns 5."}`, deepSeekAgain)
	_, _, stored := talk(t, m, nil, false, Turn{Text: "How many?"}, result("a"), result("b"))
	require.Contains(t, string(stored), "Ada earns")
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, stored)
	require.NoError(t, err)
	c.TrimResults(func(r PastResult) (string, bool) { return Withheld, r.CallID == "a" })
	reply, err := c.Send(t.Context(), Turn{Text: "Sure?"})
	require.NoError(t, err)
	assert.Equal(t, "Yes.", reply.Text)
	require.Len(t, api.bodies, 4, "nothing was refused")
	after, err := c.History()
	require.NoError(t, err)
	for _, s := range []string{asJSON(t, api.bodies[3]), string(after)} {
		assert.NotContains(t, s, "Ada earns")
		assert.Contains(t, s, "I should search.", "what came before it stays")
	}
}
