package assistant

import "testing"

func TestATagIsNotNamedForTheWordTag(t *testing.T) {
	for asked, want := range map[string]string{
		"Please put the tag workshop on the loans table": "workshop",
		"Add the tag workshop to loans":                  "workshop",
		`Add "tag workshop" to loans`:                    "tag workshop",
		"Add the tag tag workshop to loans":              "tag workshop",
		"Mark loans for the workshop":                    "tag workshop",
	} {
		got := bareTag(apiCall{Operation: "postAssetsTagsID", Body: []byte(`{"tag":"tag workshop"}`)}, asked)
		if string(got.Body) != `{"tag":"`+want+`"}` {
			t.Errorf("%s: %s", asked, got.Body)
		}
	}
}
