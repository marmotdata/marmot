package assistant

import "testing"

func TestBareInput(t *testing.T) {
	for text, want := range map[string]bool{
		`{"query":"postAssetsTagsID"}`: true,
		`{"cursor":"","kinds":["asset","..??"],"limit":10,"owner":"","providers":[]?"}`: true,
		"{\n  \"query\": \"orders\"\n}":          true,
		`{}`:                                     false,
		`{"name": "orders"} is what it returns.`: false,
		"{\"name\": \"orders\n\nThat is the first field.": false,
		"The orders table is owned by Sales.":             false,
	} {
		if got := bareInput(text); got != want {
			t.Errorf("bareInput(%q) = %v, want %v", text, got, want)
		}
	}
}
