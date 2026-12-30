package llm

import (
	"encoding/json"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// streamedInputs is each call's input as a stream wrote it, by the index of its block. The client library puts {} in place of an input that is not JSON, which would pass for a call that needs none.
type streamedInputs map[int64]string

// add keeps the part of an input that event holds, if it holds one.
func (s streamedInputs) add(event anthropic.MessageStreamEventUnion) {
	if event.Type == "content_block_delta" && event.Delta.Type == "input_json_delta" {
		s[event.Index] += event.Delta.PartialJSON
	}
}

// restore gives each call of a finished reply whose input was not JSON what the model wrote, as callInput tells it.
func (s streamedInputs) restore(resp *anthropic.Message) {
	for i, written := range s {
		if i < 0 || i >= int64(len(resp.Content)) || strings.TrimSpace(written) == "" || json.Valid([]byte(written)) {
			continue
		}
		block := &resp.Content[i]
		var fields map[string]json.RawMessage
		// An input the library could read, such as one sent whole after an empty object, stands
		if json.Unmarshal([]byte(block.RawJSON()), &fields) != nil || string(fields["input"]) != "{}" {
			continue
		}
		fields["input"] = callInput(written)
		if raw, err := json.Marshal(fields); err == nil {
			_ = block.UnmarshalJSON(raw) //nolint:errcheck // a block that was read before, with another input
		}
	}
}
