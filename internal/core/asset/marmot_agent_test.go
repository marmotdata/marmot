package asset

import "testing"

func TestMarmotAgentAssetsAreToldApart(t *testing.T) {
	const id = "6f1c1c1e-0000-4000-8000-000000000001"
	m := MarmotAgentMRN(id)
	if m != "mrn://asset/agent/marmot/agent-"+id {
		t.Fatalf("MRN %q", m)
	}
	if got := MarmotAgentIDOf(m); got != id {
		t.Errorf("id of %q: %q", m, got)
	}
	for _, other := range []string{
		"", "not an mrn",
		"mrn://asset/agent/marmot/orders-bot",
		"mrn://asset/agent/marmot/agent-smith",
		"mrn://asset/agent/langchain/agent-" + id,
		"mrn://asset/agent/marmot@prod/agent-" + id,
		"mrn://asset/table/marmot/agent-" + id,
	} {
		if got := MarmotAgentIDOf(other); got != "" {
			t.Errorf("%q is taken for agent %q", other, got)
		}
	}

	elsewhere := "mrn://asset/agent/langchain/bot"
	for name, c := range map[string]struct {
		a    *Asset
		want string
	}{
		"no asset":             {nil, ""},
		"an agent elsewhere":   {&Asset{MRN: &elsewhere, Metadata: map[string]any{"framework": "langchain"}}, ""},
		"by metadata":          {&Asset{MRN: &elsewhere, Metadata: map[string]any{MarmotAgentKey: id}}, id},
		"with edited metadata": {&Asset{MRN: &m, Metadata: map[string]any{MarmotAgentKey: "someone-else"}}, id},
	} {
		if got := MarmotAgentID(c.a); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
