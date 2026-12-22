package llmtest

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// A scripted reply is returned as the real client returns it: without the
// model's reasoning, and with the script itself left as written.
func TestScriptedLeavesOutReasoningAsTheClientDoes(t *testing.T) {
	written := &llm.Reply{Text: "<reasoning>Count them.</reasoning>\n\nThree.", Stop: llm.StopEnd}
	m := &Scripted{Replies: []any{written, &llm.Reply{Text: "a < b", Stop: llm.StopEnd}}}
	var shown string
	reply, err := m.SendStream(context.Background(), llm.Turn{Text: "how many?"}, func(s string) { shown += s })
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "Three." || shown != "Three." {
		t.Errorf("reply %q, shown %q", reply.Text, shown)
	}
	if written.Text != "<reasoning>Count them.</reasoning>\n\nThree." {
		t.Errorf("the script was changed to %q", written.Text)
	}
	if reply, _ := m.Send(context.Background(), llm.Turn{Text: "and?"}); reply.Text != "a < b" {
		t.Errorf("reply %q", reply.Text)
	}
}
