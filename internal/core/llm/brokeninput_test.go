package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A gateway can stream a call whose input is not JSON and end the reply as if nothing was wrong. The client library then gives the call an empty input, and a tool that needs none would run. The call is told as it was written, as the OpenAI client does, so it is refused and the model hears that.
func TestAStreamedCallWithBrokenInputIsToldAsWritten(t *testing.T) {
	const input = `data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{}"}}`
	delta := func(part string) string {
		quoted, err := json.Marshal(part)
		require.NoError(t, err)
		return strings.Replace(input, `"{}"`, string(quoted), 1)
	}
	for name, c := range map[string]struct {
		parts      []string
		told, kept string
	}{
		"broken":                    {[]string{`{"source": `, `oops`}, `"{\"source\": oops"`, `{"input":"{\"source\": oops"}`},
		"cut short":                 {[]string{`{"source":"shop`}, `"{\"source\":\"shop"`, `{"input":"{\"source\":\"shop"}`},
		"whole":                     {[]string{`{"source":`, `"shop"}`}, `{"source":"shop"}`, `{"source":"shop"}`},
		"empty":                     {[]string{""}, `{}`, `{}`},
		"an empty object, then all": {[]string{`{}`, `{"source":"shop"}`}, `{"source":"shop"}`, `{"source":"shop"}`},
	} {
		for _, stop := range []string{"tool_use", "end_turn"} {
			t.Run(name+", "+stop, func(t *testing.T) {
				var deltas []string
				for _, p := range c.parts {
					deltas = append(deltas, delta(p))
				}
				stream := strings.Replace(streamed, input, strings.Join(deltas, "\n\nevent: content_block_delta\n"), 1)
				stream = strings.Replace(stream, `"stop_reason":"tool_use"`, `"stop_reason":"`+stop+`"`, 1)
				api := &fakeMessagesAPI{t: t, replies: []string{stream, message("end_turn", `{"type":"text","text":"Done."}`, 1, 1)}}
				chat, err := newTestModel(t, api).Chat("c", "s", testTools(), nil)
				require.NoError(t, err)
				reply, err := chat.SendStream(context.Background(), Turn{Text: "go"}, nil)
				require.NoError(t, err)
				assert.Equal(t, StopToolUse, reply.Stop)
				assert.Equal(t, "Looking it up.", reply.Text)
				require.Len(t, reply.Calls, 1)
				assert.Equal(t, c.told, string(reply.Calls[0].Input))

				_, err = chat.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "toolu_9", Content: "not valid", IsError: true}}})
				require.NoError(t, err)
				content := api.requests[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)
				require.Len(t, content, 3)
				assert.Equal(t, "sig-abc", content[0].(map[string]any)["signature"])
				assert.JSONEq(t, c.kept, asJSON(t, content[2].(map[string]any)["input"]))
			})
		}
	}
}
