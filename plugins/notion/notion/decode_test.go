package notion

import (
	"encoding/json"
	"testing"
)

// TestSearchResponseDecodesDataSourceSchema checks a data source whose title property is the documented empty schema object decodes, while a page's title property still yields its text.
func TestSearchResponseDecodesDataSourceSchema(t *testing.T) {
	body := `{"results":[
		{"object":"data_source","id":"ds-1","title":[{"plain_text":"Docs"}],
		 "properties":{"Name":{"id":"title","name":"Name","type":"title","title":{}}}},
		{"object":"page","id":"p-1",
		 "properties":{"Name":{"id":"title","type":"title","title":[{"plain_text":"Onboarding"}]}}}
	],"has_more":false}`

	var resp searchResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decoding search response: %v", err)
	}
	if got := resp.Results[0].title(); got != "Docs" {
		t.Errorf("data source title = %q, want Docs", got)
	}
	if got := resp.Results[1].title(); got != "Onboarding" {
		t.Errorf("page title = %q, want Onboarding", got)
	}
}
