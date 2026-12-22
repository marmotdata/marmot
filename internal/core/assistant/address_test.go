package assistant

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestTheInstanceAddressComesFromTheRootURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://acme.marmotdata.cloud":         "https://acme.marmotdata.cloud",
		"https://marmot.example.com/":           "https://marmot.example.com",
		"http://127.0.0.1:8080":                 "http://127.0.0.1:8080",
		"https://example.com/marmot/":           "https://example.com/marmot",
		"":                                      "",
		"acme.marmotdata.cloud":                 "",
		"ftp://acme.marmotdata.cloud":           "",
		"https://user:pw@acme.marmotdata.cloud": "",
		"https://acme.marmotdata.cloud/?a=b":    "",
	} {
		if got := instanceAddress(in); got != want {
			t.Errorf("instanceAddress(%q) = %q, want %q", in, got, want)
		}
	}
}

// gpt-oss told people their MCP server was at https://<your-marmot-server>/api/v1/mcp, as the docs write it.
func TestPlaceholdersForMarmotsAddressBecomeTheInstances(t *testing.T) {
	const at = "https://acme.marmotdata.cloud"
	for in, want := range map[string]string{
		"Point it at `https://<your-marmot-server>/api/v1/mcp`.":     "Point it at `https://acme.marmotdata.cloud/api/v1/mcp`.",
		"the MCP endpoint `https://<your‑marmot‑host>/api/v1/mcp`":   "the MCP endpoint `https://acme.marmotdata.cloud/api/v1/mcp`",
		"curl https://<instance>.marmotdata.cloud/api/v1/assets":     "curl https://acme.marmotdata.cloud/api/v1/assets",
		"Allowed Callback URLs: https://your-marmot-domain.com/auth": "Allowed Callback URLs: https://acme.marmotdata.cloud/auth",
		"<marmot-host>/api/v1":                                    "https://acme.marmotdata.cloud/api/v1",
		"your MCP endpoint (`http://<host>/api/v1/mcp`)":          "your MCP endpoint (`https://acme.marmotdata.cloud/api/v1/mcp`)",
		"Kafka at https://<host>/topics":                          "Kafka at https://<host>/topics",
		"your Marmot MCP endpoint (`/api/v1/mcp`)":                "your Marmot MCP endpoint (`https://acme.marmotdata.cloud/api/v1/mcp`)",
		"curl -X POST /api/v1/lineage/batch":                      "curl -X POST https://acme.marmotdata.cloud/api/v1/lineage/batch",
		"url: f\"{base_url}/api/v1/mcp\"":                         "url: f\"{base_url}/api/v1/mcp\"",
		"https://grafana.example.com/api/v1/query":                "https://grafana.example.com/api/v1/query",
		"the MCP URL `<your‑host>/api/v1/mcp`":                    "the MCP URL `https://acme.marmotdata.cloud/api/v1/mcp`",
		"Kafka at <your-kafka-host>:9092":                         "Kafka at <your-kafka-host>:9092",
		"Grafana at https://<grafana-host>, token <your-api-key>": "Grafana at https://<grafana-host>, token <your-api-key>",
		"Kafka at <host>:9092":                                    "Kafka at <host>:9092",
	} {
		if got := withAddress(in, at); got != want {
			t.Errorf("withAddress(%q) = %q, want %q", in, got, want)
		}
	}
	if got := withAddress("https://<your-marmot-server>/api/v1", ""); got != "https://<your-marmot-server>/api/v1" {
		t.Errorf("with no address known, the text changed: %q", got)
	}
}

func TestThePromptNamesTheInstancesAddressOnlyWhenKnown(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	with := systemPrompt(ops, nil, "https://acme.marmotdata.cloud", "")
	if !strings.Contains(with, "https://acme.marmotdata.cloud/api/v1/mcp") || !strings.Contains(with, "https://acme.marmotdata.cloud/api/v1.") {
		t.Errorf("the prompt does not give the MCP server and API addresses")
	}
	if with != systemPrompt(ops, nil, "https://acme.marmotdata.cloud", "") {
		t.Errorf("the prompt changed between turns of one instance")
	}
	if strings.Contains(systemPrompt(ops, nil, "", ""), "This Marmot is at") {
		t.Errorf("the prompt names an address none was given for")
	}
}

// The model reads the docs with the instance's own address in them, and an answer that still writes a placeholder shows the address.
func TestATurnGivesTheInstancesAddressForTheDocsPlaceholder(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("d1", toolDocsPage, map[string]any{"url": "https://marmotdata.io/docs/api-reference"})),
		func(turn llm.Turn) *llm.Reply {
			if len(turn.Results) != 1 || !strings.Contains(turn.Results[0].Content, "https://acme.marmotdata.cloud/api/v1") || strings.Contains(turn.Results[0].Content, "<your-marmot-server>") {
				t.Errorf("the docs page read was not given the instance's address")
			}
			return answer("The API is at `https://<your-marmot-server>/api/v1`.")
		},
	)
	h.svc.address = "https://acme.marmotdata.cloud"
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Where is the API?", nil, e); err != nil {
		t.Fatal(err)
	}
	texts, _ := replyAndPages(t, e)
	if len(texts) != 1 || texts[0] != "The API is at `https://acme.marmotdata.cloud/api/v1`." {
		t.Errorf("texts = %q", texts)
	}
}

func TestLinksToThisInstanceBecomePages(t *testing.T) {
	const at = "https://acme.example.com"
	for in, want := range map[string]string{
		"It is at <https://acme.example.com/discover/table/postgresql/orders>.": "It is at [https://acme.example.com/discover/table/postgresql/orders](/discover/table/postgresql/orders).",
		"[orders](https://acme.example.com/discover/table/postgresql/orders)":   "[orders](/discover/table/postgresql/orders)",
		"home is <https://acme.example.com/>":                                   "home is [https://acme.example.com/](/)",
		"[x](https://acme.example.com.evil.test/discover)":                      "x",
		"<https://acme.example.com.evil.test/discover>":                         "",
		"[x](https://acme.example.com//evil.test)":                              "x",
		"<https://acme.example.com/discover?q=](https://evil.test/a)>":          "",
		"[x](https://evil.test/?u=https://acme.example.com/discover)":           "x",
	} {
		if got := sanitize(ownLinks(in, at)); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
	if got := ownLinks("<https://acme.example.com/>", ""); got != "<https://acme.example.com/>" {
		t.Errorf("with no address known, the text changed: %q", got)
	}
}
