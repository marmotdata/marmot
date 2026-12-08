package elasticsearch

import (
	"testing"
)

// TestFlattenMappingPropertiesOrder checks columns come out sorted by full field name, nested fields in place, on every call rather than in Go's random map order, so an unchanged mapping never rewrites the stored schema.
func TestFlattenMappingPropertiesOrder(t *testing.T) {
	properties := map[string]interface{}{
		"title":     map[string]interface{}{"type": "text"},
		"author":    map[string]interface{}{"properties": map[string]interface{}{"name": map[string]interface{}{"type": "keyword"}, "email": map[string]interface{}{"type": "keyword"}}},
		"published": map[string]interface{}{"type": "date"},
		"body":      map[string]interface{}{"type": "text"},
		"views":     map[string]interface{}{"type": "long"},
		"id":        map[string]interface{}{"type": "keyword"},
	}
	want := []string{"author.email", "author.name", "body", "id", "published", "title", "views"}
	for i := 0; i < 50; i++ {
		columns := flattenMappingProperties("", properties)
		got := make([]string, len(columns))
		for j, c := range columns {
			got[j], _ = c["name"].(string)
		}
		if len(got) != len(want) {
			t.Fatalf("call %d: got %v, want %v", i, got, want)
		}
		for j := range want {
			if got[j] != want[j] {
				t.Fatalf("call %d: got %v, want %v", i, got, want)
			}
		}
	}
}
