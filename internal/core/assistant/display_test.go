package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// readsAPI answers reads of these paths, and refuses everything else as the API does what the person may not see.
type readsAPI map[string]string

func (f readsAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, ok := f[r.URL.Path+"?"+r.URL.RawQuery]
	if !ok {
		body, ok = f[r.URL.Path]
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func describeFor(t *testing.T, api readsAPI, c apiCall) (*Display, *apiCall) {
	t.Helper()
	p, err := prepare(c)
	if err != nil {
		t.Fatalf("prepare %s: %v", c.Operation, err)
	}
	return describeChange(t.Context(), &transport{api: api, token: "t"}, p, c.PathParams)
}

func body(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestDisplayForCommonChanges(t *testing.T) {
	api := readsAPI{
		"/api/v1/users/me":                    `{"id":"u1","preferences":{"theme":"light","language":"en","notifications":{"mention":true,"digest":false}}}`,
		"/api/v1/assets/a1":                   `{"id":"a1","name":"orders","description":"Orders placed online.","tags":["finance"],"metadata":{"tier":"gold"}}`,
		"/api/v1/assets/a2":                   `{"id":"a2","name":"customers"}`,
		"/api/v1/assets/qualified-name":       `{"id":"a3","name":"shipments"}`,
		"/api/v1/assets/terms/a1":             `[{"term_id":"g2","term_name":"Revenue"}]`,
		"/api/v1/assets/field-annotations/a1": `{"annotations":[{"schema":"","path":"email","pii":false,"certified":true}]}`,
		"/api/v1/glossary/g1":                 `{"id":"g1","name":"Churn (old)","definition":"Customers who left."}`,
		"/api/v1/glossary/g2":                 `{"id":"g2","name":"Revenue","definition":"Money in."}`,
		"/api/v1/assets/by-glossary-term/g1":  `{"assets":[],"total":3}`,
		"/api/v1/products/p1":                 `{"id":"p1","name":"Checkout","description":"Everything about checkout.","owners":[{"id":"u1","name":"Alice","type":"user"}]}`,
		"/api/v1/products/resolved-assets/p1": `{"total":12}`,
		"/api/v1/products/p2":                 `{"id":"p2","name":"Returns"}`,
		"/api/v1/products/resolved-assets/p2": `{"manual_assets":["a1"],"dynamic_assets":["a2"],"total":2}`,
		"/api/v1/query/saved/q1":              `{"id":"q1","name":"Big orders","sql":"select * from orders where total > 100","source":"warehouse"}`,
		"/api/v1/docs/pages/d1":               `{"id":"d1","title":"Runbook","content":"one two three","parent_id":"d2","position":0}`,
		"/api/v1/docs/pages/d2":               `{"id":"d2","title":"Operations"}`,
		"/api/v1/docs/pages/d3":               `{"id":"d3","title":"Archive"}`,
	}
	idp := func(id string) map[string]string { return map[string]string{"id": id} }
	cases := []struct {
		name string
		call apiCall
		want Display
		undo *apiCall
	}{
		{"dark mode", apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"theme": "dark"}})},
			Display{Title: "Switch to dark mode", DoneTitle: "Switched to dark mode", Verb: "Switch", Changes: []FieldChange{{Field: "Theme", Before: "Light", After: "Dark"}}},
			&apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"theme": "light"}})}},
		{"language", apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"language": "es"}})},
			Display{Title: "Switch the language to Spanish", DoneTitle: "Switched the language to Spanish", Verb: "Switch", Changes: []FieldChange{{Field: "Language", Before: "English", After: "Spanish"}}},
			&apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"language": "en"}})}},
		{"one notification", apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"notifications": map[string]bool{"mention": false}}})},
			Display{Title: "Turn off mention notifications", DoneTitle: "Turned off mention notifications", Verb: "Turn off", Changes: []FieldChange{{Field: "Mention notifications", Before: "On", After: "Off"}}},
			&apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"notifications": map[string]bool{"mention": true}}})}},
		{"one notification changed among several sent", apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"notifications": map[string]bool{"mention": false, "digest": false}}})},
			Display{Title: "Turn off mention notifications", DoneTitle: "Turned off mention notifications", Verb: "Turn off", Changes: []FieldChange{{Field: "Mention notifications", Before: "On", After: "Off"}}},
			&apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"notifications": map[string]bool{"mention": true}}})}},
		{"add tag", apiCall{Operation: "postAssetsTagsID", PathParams: idp("a1"), Body: body(map[string]string{"tag": "pii"})},
			Display{Title: "Tag orders as pii", DoneTitle: "Tagged orders as pii", Verb: "Add tag", Changes: []FieldChange{{Field: "Tags", Before: "finance", After: "finance, pii"}}},
			&apiCall{Operation: "deleteAssetsTagsID", PathParams: idp("a1"), Body: body(map[string]string{"tag": "pii"})}},
		{"remove tag", apiCall{Operation: "deleteAssetsTagsID", PathParams: idp("a1"), Body: body(map[string]string{"tag": "finance"})},
			Display{Title: "Remove the tag finance from orders", DoneTitle: "Removed the tag finance from orders", Verb: "Remove", Changes: []FieldChange{{Field: "Tags", Before: "finance", After: "None"}}},
			&apiCall{Operation: "postAssetsTagsID", PathParams: idp("a1"), Body: body(map[string]string{"tag": "finance"})}},
		{"describe asset", apiCall{Operation: "putAssetsID", PathParams: idp("a1"), Body: body(map[string]string{"description": "Every order."})},
			Display{Title: "Update the description of orders", DoneTitle: "Updated the description of orders", Verb: "Update", Changes: []FieldChange{{Field: "Description", Before: "Orders placed online.", After: "Every order."}}},
			&apiCall{Operation: "putAssetsID", PathParams: idp("a1"), Body: body(map[string]string{"description": "Orders placed online."})}},
		{"asset metadata", apiCall{Operation: "putAssetsID", PathParams: idp("a1"), Body: body(map[string]any{"metadata": map[string]string{"tier": "silver"}})},
			Display{Title: "Update orders", DoneTitle: "Updated orders", Verb: "Update", Changes: []FieldChange{{Field: "Tier", Before: "gold", After: "silver"}}}, nil},
		{"link term", apiCall{Operation: "postAssetsTermsID", PathParams: idp("a1"), Body: body(map[string][]string{"term_ids": {"g1"}})},
			Display{Title: "Link the term Churn (old) to orders", DoneTitle: "Linked the term Churn (old) to orders", Verb: "Link", Changes: []FieldChange{{Field: "Glossary terms", Before: "Revenue", After: "Revenue, Churn (old)"}}},
			&apiCall{Operation: "deleteAssetsTermsID", PathParams: idp("a1"), Body: body(map[string]string{"term_id": "g1"})}},
		{"unlink term", apiCall{Operation: "deleteAssetsTermsID", PathParams: idp("a1"), Body: body(map[string]string{"term_id": "g2"})},
			Display{Title: "Unlink the term Revenue from orders", DoneTitle: "Unlinked the term Revenue from orders", Verb: "Unlink", Changes: []FieldChange{{Field: "Glossary terms", Before: "Revenue", After: "None"}}},
			&apiCall{Operation: "postAssetsTermsID", PathParams: idp("a1"), Body: body(map[string][]string{"term_ids": {"g2"}})}},
		{"column pii", apiCall{Operation: "putAssetsFieldAnnotationsID", PathParams: idp("a1"), Body: body(map[string]any{"path": "email", "pii": true})},
			Display{Title: "Mark email in orders as personal data", DoneTitle: "Marked email in orders as personal data", Verb: "Mark", Changes: []FieldChange{{Field: "Personal data", Before: "No", After: "Yes"}}}, nil},
		{"new term", apiCall{Operation: "postGlossary", Body: body(map[string]string{"name": "ARR", "definition": "Annual recurring revenue."})},
			Display{Title: "Add the glossary term ARR", DoneTitle: "Added the glossary term ARR", Verb: "Add term", Changes: []FieldChange{{Field: "Definition", After: "Annual recurring revenue."}}}, nil},
		{"rename term", apiCall{Operation: "putGlossaryID", PathParams: idp("g2"), Body: body(map[string]string{"name": "Gross revenue"})},
			Display{Title: "Rename the glossary term Revenue to Gross revenue", DoneTitle: "Renamed the glossary term Revenue to Gross revenue", Verb: "Rename", Changes: []FieldChange{{Field: "Name", Before: "Revenue", After: "Gross revenue"}}},
			&apiCall{Operation: "putGlossaryID", PathParams: idp("g2"), Body: body(map[string]string{"name": "Revenue"})}},
		{"delete term", apiCall{Operation: "deleteGlossaryID", PathParams: idp("g1")},
			Display{Title: "Delete the glossary term Churn (old)", DoneTitle: "Deleted the glossary term Churn (old)", Verb: "Delete", Changes: []FieldChange{{Field: "Glossary", Before: "Churn (old)", After: "Deleted"}, {Field: "Assets", After: "3 lose this term"}}}, nil},
		{"product description", apiCall{Operation: "putProductsID", PathParams: idp("p1"), Body: body(map[string]string{"description": "All of checkout."})},
			Display{Title: "Update the data product Checkout", DoneTitle: "Updated the data product Checkout", Verb: "Update", Changes: []FieldChange{{Field: "Description", Before: "Everything about checkout.", After: "All of checkout."}}},
			&apiCall{Operation: "putProductsID", PathParams: idp("p1"), Body: body(map[string]string{"description": "Everything about checkout."})}},
		{"product owners", apiCall{Operation: "putProductsID", PathParams: idp("p1"), Body: body(map[string]any{"owners": []map[string]string{{"id": "u1", "type": "user"}, {"id": "x", "type": "team"}}})},
			Display{Title: "Update the data product Checkout", DoneTitle: "Updated the data product Checkout", Verb: "Update", Changes: []FieldChange{{Field: "Owners", Before: "Alice", After: "Alice, a team"}}}, nil},
		{"delete product", apiCall{Operation: "deleteProductsID", PathParams: idp("p1")},
			Display{Title: "Delete the data product Checkout", DoneTitle: "Deleted the data product Checkout", Verb: "Delete", Changes: []FieldChange{{Field: "Data product", Before: "Checkout", After: "Deleted"}, {Field: "Assets", After: "12 leave this product"}}}, nil},
		{"add to product", apiCall{Operation: "postProductsAssetsID", PathParams: idp("p1"), Body: body(map[string][]string{"asset_ids": {"a1", "a2"}})},
			Display{Title: "Add 2 assets to the data product Checkout", DoneTitle: "Added 2 assets to the data product Checkout", Verb: "Add", Changes: []FieldChange{{Field: "Assets", After: "orders and customers"}}}, nil},
		{"take from product", apiCall{Operation: "deleteProductsAssetsIDAssetID", PathParams: map[string]string{"id": "p2", "assetId": "a1"}},
			Display{Title: "Remove orders from the data product Returns", DoneTitle: "Removed orders from the data product Returns", Verb: "Remove", Changes: []FieldChange{{Field: "Assets", After: "orders leaves this product"}}},
			&apiCall{Operation: "postProductsAssetsID", PathParams: idp("p2"), Body: body(map[string][]string{"asset_ids": {"a1"}})}},
		{"take from product what a rule put there", apiCall{Operation: "deleteProductsAssetsIDAssetID", PathParams: map[string]string{"id": "p2", "assetId": "a2"}},
			Display{Title: "Remove customers from the data product Returns", DoneTitle: "Removed customers from the data product Returns", Verb: "Remove", Changes: []FieldChange{{Field: "Assets", After: "customers leaves this product"}}}, nil},
		{"save query", apiCall{Operation: "createSavedQuery", Body: body(map[string]string{"name": "Small orders", "sql": "select 1", "source": "warehouse"})},
			Display{Title: "Save the query Small orders", DoneTitle: "Saved the query Small orders", Verb: "Save", Changes: []FieldChange{{Field: "SQL", After: "select 1"}, {Field: "Source", After: "warehouse"}}}, nil},
		{"update query", apiCall{Operation: "updateSavedQuery", PathParams: idp("q1"), Body: body(map[string]string{"name": "Big orders", "sql": "select * from orders where total > 500", "source": "warehouse"})},
			Display{Title: "Update the saved query Big orders", DoneTitle: "Updated the saved query Big orders", Verb: "Update", Changes: []FieldChange{
				{Field: "Name", Before: "Big orders", After: "Big orders"},
				{Field: "SQL", Before: "select * from orders where total > 100", After: "select * from orders where total > 500"},
				{Field: "Source", Before: "warehouse", After: "warehouse"}}},
			&apiCall{Operation: "updateSavedQuery", PathParams: idp("q1"), Body: body(map[string]string{"name": "Big orders", "sql": "select * from orders where total > 100", "source": "warehouse"})}},
		{"delete query", apiCall{Operation: "deleteSavedQuery", PathParams: idp("q1")},
			Display{Title: "Delete the saved query Big orders", DoneTitle: "Deleted the saved query Big orders", Verb: "Delete", Changes: []FieldChange{{Field: "Saved query", Before: "Big orders", After: "Deleted"}}}, nil},
		{"new page", apiCall{Operation: "postDocsEntityPages", PathParams: map[string]string{"entityType": "asset", "entityId": "a1"}, Body: body(map[string]string{"title": "How to load", "content": "Run the loader twice."})},
			Display{Title: "Add the page How to load to orders", DoneTitle: "Added the page How to load to orders", Verb: "Add page", Changes: []FieldChange{{Field: "Content", After: "4 words"}}}, nil},
		{"new page of an asset named by its MRN", apiCall{Operation: "postDocsEntityPages", PathParams: map[string]string{"entityType": "asset", "entityId": "mrn://asset/table/postgres/shipments"}, Body: body(map[string]string{"title": "How to load", "content": "Run the loader twice."})},
			Display{Title: "Add the page How to load to shipments", DoneTitle: "Added the page How to load to shipments", Verb: "Add page", Changes: []FieldChange{{Field: "Content", After: "4 words"}}}, nil},
		{"edit page", apiCall{Operation: "putDocsPage", PathParams: map[string]string{"pageId": "d1"}, Body: body(map[string]string{"content": "one two three four"})},
			Display{Title: "Update the page Runbook", DoneTitle: "Updated the page Runbook", Verb: "Update", Changes: []FieldChange{{Field: "Content", Before: "3 words", After: "4 words"}}},
			&apiCall{Operation: "putDocsPage", PathParams: map[string]string{"pageId": "d1"}, Body: body(map[string]string{"content": "one two three"})}},
		{"move page", apiCall{Operation: "putDocsPageMove", PathParams: map[string]string{"pageId": "d1"}, Body: body(map[string]any{"parent_id": "d3", "position": 0})},
			Display{Title: "Move the page Runbook", DoneTitle: "Moved the page Runbook", Verb: "Move", Changes: []FieldChange{{Field: "Under", Before: "Operations", After: "Archive"}, {Field: "Position", Before: "0", After: "0"}}}, nil},
		{"delete page", apiCall{Operation: "deleteDocsPage", PathParams: map[string]string{"pageId": "d1"}},
			Display{Title: "Delete the page Runbook", DoneTitle: "Deleted the page Runbook", Verb: "Delete", Changes: []FieldChange{{Field: "Page", Before: "Runbook", After: "Deleted"}}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, undo := describeFor(t, api, tc.call)
			if !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("display =\n %+v\nwant\n %+v", *got, tc.want)
			}
			if (undo == nil) != (tc.undo == nil) {
				t.Fatalf("undo = %+v, want %+v", undo, tc.undo)
			}
			if undo != nil {
				if undo.Operation != tc.undo.Operation || !reflect.DeepEqual(undo.PathParams, tc.undo.PathParams) || string(undo.Body) != string(tc.undo.Body) {
					t.Errorf("undo = %s %v %s, want %s %v %s", undo.Operation, undo.PathParams, undo.Body, tc.undo.Operation, tc.undo.PathParams, tc.undo.Body)
				}
				// Every change with an undo can be compared with what is there before it is undone
				p, err := prepare(tc.call)
				if err != nil {
					t.Fatal(err)
				}
				if _, known := changeStands(t.Context(), &transport{api: api, token: "t"}, p, tc.call.PathParams); !known {
					t.Errorf("the undo cannot be checked against what is there")
				}
				// Every undo is itself an allowed request
				if _, err := prepare(*undo); err != nil {
					t.Errorf("undo does not prepare: %v", err)
				}
			}
		})
	}
}

func TestDisplayWithoutReadsSaysOnlyWhatTheRequestDoes(t *testing.T) {
	// The person may read nothing: the card still says what changes, without names or values it could not read, and offers no undo
	got, undo := describeFor(t, readsAPI{}, apiCall{Operation: "postAssetsTagsID", PathParams: map[string]string{"id": "a1"}, Body: body(map[string]string{"tag": "pii"})})
	want := Display{Title: "Tag the asset as pii", DoneTitle: "Tagged the asset as pii", Verb: "Add tag", Changes: []FieldChange{{Field: "Tags", After: "pii"}}}
	if !reflect.DeepEqual(*got, want) || undo != nil {
		t.Errorf("display = %+v, undo = %+v", *got, undo)
	}
	got, _ = describeFor(t, readsAPI{}, apiCall{Operation: "deleteGlossaryID", PathParams: map[string]string{"id": "g1"}})
	if got.Title != "Delete a glossary term" || len(got.Changes) != 0 {
		t.Errorf("display = %+v", *got)
	}
	got, undo = describeFor(t, readsAPI{}, apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"theme": "dark"}})})
	if got.Title != "Switch to dark mode" || got.Changes[0].Before != "" || undo != nil {
		t.Errorf("display = %+v, undo = %+v", *got, undo)
	}
}

func TestDisplayFallsBackToTheSummaryAndTheBody(t *testing.T) {
	got, undo := describeFor(t, readsAPI{}, apiCall{Operation: "postGlossaryRelatedID", PathParams: map[string]string{"id": "g1"}, Body: body(map[string]string{"term_id": "g2"})})
	want := Display{Title: "Add a related term", Verb: "Apply", Changes: []FieldChange{{Field: "Term id", After: "g2"}}}
	if !reflect.DeepEqual(*got, want) || undo != nil {
		t.Errorf("display = %+v, undo = %+v", *got, undo)
	}
	got, _ = describeFor(t, readsAPI{}, apiCall{Operation: "deleteLineageDirectID", PathParams: map[string]string{"id": "e1"}})
	if got.Title != "Delete direct lineage" || got.Verb != "Remove" || len(got.Changes) != 0 {
		t.Errorf("display = %+v", *got)
	}
}

func TestDisplayCapsItsLines(t *testing.T) {
	meta := map[string]string{}
	for _, k := range strings.Fields("a b c d e f g h i j") {
		meta[k] = k
	}
	got, _ := describeFor(t, readsAPI{}, apiCall{Operation: "putAssetsID", PathParams: map[string]string{"id": "a1"}, Body: body(map[string]any{"metadata": meta})})
	if len(got.Changes) != maxChangeLines || got.Changes[maxChangeLines-1].After != "3 more fields" {
		t.Errorf("changes = %+v", got.Changes)
	}
}

// A page on something that does not exist is refused before a card is shown for it.
func TestAPageOnNothingIsNotAskedFor(t *testing.T) {
	api := readsAPI{"/api/v1/docs/entity/asset/a1/pages": `{"pages":[]}`}
	for id, want := range map[string]bool{"a1": false, "a9": true} {
		params := map[string]string{"entityType": "asset", "entityId": id}
		p, err := prepare(apiCall{Operation: "postDocsEntityPages", PathParams: params, Body: body(map[string]string{"title": "Notes"})})
		if err != nil {
			t.Fatal(err)
		}
		if got := (&transport{api: api, token: "t"}).missing(t.Context(), p, params); got != want {
			t.Errorf("%s: missing = %v", id, got)
		}
	}
}

// A change that takes away what kept data in is the moment to say so, and any other change says nothing of it.
func TestClearingAMarkThatProtectsSaysSo(t *testing.T) {
	api := readsAPI{
		"/api/v1/assets/a1":                   `{"id":"a1","name":"people","tags":["pii","finance"]}`,
		"/api/v1/assets/terms/a1":             `[{"term_id":"g1","term_name":"Confidential"},{"term_id":"g2","term_name":"Revenue"}]`,
		"/api/v1/assets/field-annotations/a1": `{"annotations":[{"schema":"","path":"email","pii":true,"glossary_terms":[{"id":"g1","name":"Confidential"},{"id":"g2","name":"Revenue"}]},{"schema":"","path":"town","pii":false}]}`,
		"/api/v1/glossary/g1":                 `{"id":"g1","name":"Confidential"}`,
		"/api/v1/glossary/g2":                 `{"id":"g2","name":"Revenue"}`,
	}
	id := func(id string) map[string]string { return map[string]string{"id": id} }
	column := func(v map[string]any) apiCall {
		return apiCall{Operation: "putAssetsFieldAnnotationsID", PathParams: id("a1"), Body: body(v)}
	}
	for name, tc := range map[string]struct {
		call apiCall
		says bool
	}{
		"clear a column's mark":             {column(map[string]any{"path": "email", "pii": false}), true},
		"clear a mark that is not there":    {column(map[string]any{"path": "town", "pii": false}), false},
		"mark a column":                     {column(map[string]any{"path": "town", "pii": true}), false},
		"take a column's protecting term":   {column(map[string]any{"path": "email", "glossary_term_ids": []string{"g2"}}), true},
		"take a column's other term":        {column(map[string]any{"path": "email", "glossary_term_ids": []string{"g1"}}), false},
		"describe a marked column":          {column(map[string]any{"path": "email", "description": "Where to write."}), false},
		"remove a protecting tag":           {apiCall{Operation: "deleteAssetsTagsID", PathParams: id("a1"), Body: body(map[string]string{"tag": "pii"})}, true},
		"remove another tag":                {apiCall{Operation: "deleteAssetsTagsID", PathParams: id("a1"), Body: body(map[string]string{"tag": "finance"})}, false},
		"add a protecting tag":              {apiCall{Operation: "postAssetsTagsID", PathParams: id("a1"), Body: body(map[string]string{"tag": "gdpr"})}, false},
		"replace the tags without it":       {apiCall{Operation: "putAssetsID", PathParams: id("a1"), Body: body(map[string]any{"tags": []string{"finance"}})}, true},
		"replace the tags and keep it":      {apiCall{Operation: "putAssetsID", PathParams: id("a1"), Body: body(map[string]any{"tags": []string{"pii"}})}, false},
		"unlink a protecting term":          {apiCall{Operation: "deleteAssetsTermsID", PathParams: id("a1"), Body: body(map[string]string{"term_id": "g1"})}, true},
		"unlink another term":               {apiCall{Operation: "deleteAssetsTermsID", PathParams: id("a1"), Body: body(map[string]string{"term_id": "g2"})}, false},
		"delete a protecting term":          {apiCall{Operation: "deleteGlossaryID", PathParams: id("g1")}, true},
		"delete another term":               {apiCall{Operation: "deleteGlossaryID", PathParams: id("g2")}, false},
		"rename a protecting term":          {apiCall{Operation: "putGlossaryID", PathParams: id("g1"), Body: body(map[string]string{"name": "Internal"})}, true},
		"rename one so that it still does":  {apiCall{Operation: "putGlossaryID", PathParams: id("g1"), Body: body(map[string]string{"name": "Strictly confidential"})}, false},
		"write a protecting term's meaning": {apiCall{Operation: "putGlossaryID", PathParams: id("g1"), Body: body(map[string]string{"definition": "Not for others."})}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := describeFor(t, api, tc.call)
			last := got.Changes[len(got.Changes)-1]
			if said := last == (FieldChange{After: "Models outside your network may then be sent this data"}); said != tc.says {
				t.Errorf("said = %v, want %v: %+v", said, tc.says, got.Changes)
			}
		})
	}
}
