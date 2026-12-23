package modelconn

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// standIn answers in place of a model's server and keeps every request it was sent.
type standIn struct {
	reply string
	urls  []string
	sent  []string
}

func (s *standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	s.urls, s.sent = append(s.urls, r.URL.String()), append(s.sent, string(body))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(s.reply)), Request: r}, nil
}

// What the gate lets through is all OpenAI is sent, what it refuses never leaves, and OpenAI's sealed reasoning goes to no other model.
func TestTheGateAtOpenAIsOwnAddress(t *testing.T) {
	const sealed = "c2VhbGVk"
	openAI := &standIn{reply: `{"object":"response","model":"gpt-6.1-terra","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"` + sealed + `"},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"look","arguments":"{}"}],"usage":{"input_tokens":10,"output_tokens":5}}`}
	run := func(t *testing.T, rule string) (*fleet, *llmtest.Recorder, Session) {
		t.Helper()
		*openAI = standIn{reply: openAI.reply}
		f := newFleet(t, rule, member("local", LocationLocal))
		c := member("run", LocationExternal)
		c.Protocol, c.BaseURL, c.Model = ProtocolOpenAI, "https://api.openai.com/v1", "gpt-6.1-terra"
		require.NoError(t, f.svc.AddProvided(Provided{Connection: c, Build: func(Purpose) (llm.ChatModel, error) {
			return llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: c.BaseURL, Model: c.Model, APIKey: "sk-1", HTTPClient: &http.Client{Transport: openAI}})
		}}))
		return f, f.models["local"], f.run(t, func(o *Opening) {
			o.Scope, o.Tools = "scope", []llm.ToolDef{{Name: "look", Description: "Look."}}
		})
	}

	_, _, s := run(t, `{"allowed":"local_private"}`)
	_, err := s.Send(t.Context(), piece("Find it.", sensitivity.Person), nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://api.openai.com/v1/responses"}, openAI.urls)
	assert.JSONEq(t, `{"model":"gpt-6.1-terra","store":false,"max_output_tokens":16000,
		"input":[{"type":"message","role":"developer","content":"Conversation scope.\n\nYou are an agent."},{"type":"message","role":"user","content":"Find it."}],
		"tools":[{"type":"function","name":"look","description":"Look.","strict":false,"parameters":{"type":"object","properties":{}}}]}`, openAI.sent[0])
	_, err = s.Send(t.Context(), result("call_1", canary, sensitivity.Rows), nil)
	require.ErrorIs(t, err, ErrSensitiveData)
	assert.Len(t, openAI.sent, 1, "nothing left")

	_, local, s := run(t, continueOnLocal)
	_, err = s.Send(t.Context(), piece("Find it.", sensitivity.Person), nil)
	require.NoError(t, err)
	_, err = s.Send(t.Context(), result("call_1", canary, sensitivity.Rows), nil)
	require.NoError(t, err)
	assert.Len(t, openAI.sent, 1)
	assert.NotEmpty(t, local.Find(canary))
	assert.Empty(t, local.Find(sealed))
}
