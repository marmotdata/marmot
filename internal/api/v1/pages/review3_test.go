package pages

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// A day on which one person was admitted stands for them, so what is added to it is said of them.
func TestReviewADayAndSomethingElseGetNoLink(t *testing.T) {
	const at = "mrn://asset/postgresql/table/depots.public.parcels"
	assets := catalog{at: {MRN: at, Name: "parcels", Database: "depots", Schema: "public", Tags: []string{"pii"}, Columns: []sensitivity.Column{
		{Name: "receiver", Type: "text", Labels: []string{"pii"}}, {Name: "sent_on", Type: "date"}, {Name: "insulin_since", Type: "date"},
	}}}
	f := reviewed(t, &oneTable{"n", int64(1)}, sensitivity.NewClassifier(assets), assets)
	f.answers("SELECT count(*) AS n FROM parcels WHERE sent_on = '2026-12-01' AND insulin_since IS NOT NULL", "n", "1", "Covers only rows where sent_on is 1 December 2026 and insulin_since has a value.")
	p := f.made()
	w := f.call(f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`)
	assert.Equal(t, http.StatusConflict, w.Code)
	var made MadeLink
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	assert.NotContains(t, f.outside(made.Token).Body.String(), "insulin_since")
}

// What a page looks like is a look: whatever else comes in goes no further.
func TestReviewABrandHoldsNothingButALook(t *testing.T) {
	f := newFixture(t, true)
	f.asAdmin("ana")
	svg := base64.StdEncoding.EncodeToString([]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><image href="https://track.example/x"/></svg>`))
	for _, body := range []string{
		`{"color":"#0a7f5a;background:url(//track.example)"}`, `{"color":"#0a7f5a\n"}`, `{"color":"url(//track.example)"}`, `{"color":" #0a7f5a"}`, `{"color":"#0A7F5"}`, `{"color":"var(--x)"}`, `{"color":"#１23456"}`,
		`{"font":"sans; color: red"}`, `{"font":"url(//track.example/f.woff2)"}`, `{"font":"Sans"}`, `{"css":"a{}"}`, `{"logo":{"image":"//track.example/x.png"}}`, `{"logo":{"image":"data:text/html;base64,` + svg + `"}}`,
		`{"logo":{"image":"data:image/svg+xml;base64,` + svg + `"}}`, `{"logo":{"image":"data:image/png;base64,` + svg + `"}}`, `{"logo":{"image":"data:image/png,` + svg + `"}}`, `{"logo":{"image":"data:image/png;base64,"}}`, `{"logo":{"image":""}}`, `{"logo":{"image":"data:image/png;base64,` + svg + `","href":"x"}}`,
	} {
		assert.Equal(t, http.StatusBadRequest, f.call(f.ana, "PUT", "/api/v1/page-brand", body).Code, body)
	}
	assert.JSONEq(t, `{}`, f.call(f.ana, "GET", "/api/v1/page-brand", "").Body.String())
}
