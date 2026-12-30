package agent

import "testing"

func TestLeakedToolCall(t *testing.T) {
	leaked := []string{
		"<submit_result to=functions.submit_result json{\n  \"figures\": []}",
		"<|channel|>commentary to=functions.run_query <|constrain|>json",
		"run_query {\"source\": \"test\"}",
	}
	for _, s := range leaked {
		if !leakedToolCall(s) {
			t.Errorf("not caught: %q", s)
		}
	}
	for _, s := range []string{"I will check the runbook first.", "The orders table has a status column; I'll query it next."} {
		if leakedToolCall(s) {
			t.Errorf("ordinary text caught: %q", s)
		}
	}
}
