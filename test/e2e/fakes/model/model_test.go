//go:build e2e

package model

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// These tests need no stack: GOWORK=off go test -tags e2e ./fakes/model/

// recorder is a testing.TB that keeps what fails instead of failing.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func post(t *testing.T, s *Server, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.URL+"/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer a-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

const asked = `{"model":"small","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"how many?"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1_0","type":"function","function":{"name":"count","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1_0","content":"nine"}],"tools":[{"type":"function","function":{"name":"count","parameters":{"type":"object"}}}]}`

func TestAnswersByScriptAndKeepsWhatItWasSent(t *testing.T) {
	s := Start(t)
	m := s.Model("small")
	m.Script(func(r Request) Reply { return Reply{Text: "There are " + r.Told()} }, Use("count", map[string]any{"of": "eggs"}), Fail(http.StatusTooManyRequests, "busy"))

	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	read := func() {
		t.Helper()
		status, body := post(t, s, asked)
		if status != http.StatusOK {
			t.Fatalf("status %d: %s", status, body)
		}
		out.Choices = nil
		if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Choices) != 1 {
			t.Fatalf("not one choice: %v: %s", err, body)
		}
	}
	read()
	if got := out.Choices[0]; got.Message.Content != "There are nine" || got.FinishReason != "stop" || out.Model != "small" {
		t.Errorf("first reply: %+v", out)
	}
	if out.Usage.PromptTokens != InputTokens || out.Usage.CompletionTokens != OutputTokens {
		t.Errorf("usage: %+v", out.Usage)
	}
	read()
	if got := out.Choices[0]; got.FinishReason != "tool_calls" || len(got.Message.ToolCalls) != 1 || got.Message.ToolCalls[0].ID != "call_2_0" || got.Message.ToolCalls[0].Function.Arguments != `{"of":"eggs"}` {
		t.Errorf("second reply: %+v", out)
	}
	if status, body := post(t, s, asked); status != http.StatusTooManyRequests || !strings.Contains(body, "busy") {
		t.Errorf("third reply: %d %s", status, body)
	}

	sent := m.Sent()
	if len(sent) != 3 || m.Left() != 0 {
		t.Fatalf("%d requests kept and %d steps left, want 3 and 0", len(sent), m.Left())
	}
	r := sent[0]
	if r.Key != "a-key" || r.Stream || !r.Offers("count") || r.Offers("other") || r.Told() != "nine" || !strings.Contains(r.Everything(), "be brief") {
		t.Errorf("kept request: %+v", r)
	}
}

func TestStreams(t *testing.T) {
	s := Start(t)
	s.Model("small").Script(func(Request) Reply {
		return Reply{Text: "Let me count.", Calls: []Call{{Tool: "count", Input: map[string]string{"of": "eggs"}}, {Tool: "stop", Input: struct{}{}}}}
	})
	status, body := post(t, s, strings.Replace(asked, `{"model"`, `{"stream":true,"model"`, 1))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	var text, stopped string
	names, inputs := map[int]string{}, map[int]string{}
	used, done := 0, false
	lines := bufio.NewScanner(strings.NewReader(body))
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			done = true
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string     `json:"content"`
					ToolCalls []wireCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage map[string]int `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("%v: %s", err, data)
		}
		used += chunk.Usage["total_tokens"]
		for _, c := range chunk.Choices {
			text += c.Delta.Content
			stopped += c.FinishReason
			for _, call := range c.Delta.ToolCalls {
				names[call.Index] += call.Function.Name
				inputs[call.Index] += call.Function.Arguments
			}
		}
	}
	if text != "Let me count." || stopped != "tool_calls" || used != InputTokens+OutputTokens || !done {
		t.Errorf("text %q, stopped %q, used %d, done %v", text, stopped, used, done)
	}
	if names[0] != "count" || inputs[0] != `{"of":"eggs"}` || names[1] != "stop" || inputs[1] != `{}` {
		t.Errorf("calls: %v %v", names, inputs)
	}
}

func TestWhatNobodyScriptedFailsTheTest(t *testing.T) {
	r := &recorder{TB: t}
	s := Start(r)
	s.Model("small")
	for body, want := range map[string]string{asked: "past the end of its script", strings.Replace(asked, "small", "large", 1): `model "large"`, "{": "cannot read"} {
		r.errs = nil
		if status, _ := post(t, s, body); status < 400 {
			t.Errorf("%s: status %d", want, status)
		}
		if len(r.errs) != 1 || !strings.Contains(r.errs[0], want) {
			t.Errorf("want one failure about %q, got %q", want, r.errs)
		}
	}
}
