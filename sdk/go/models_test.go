package marmot

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A generated type for an enum once made every answer with a location unreadable, and sent one as an object.
func TestAModelsLocationIsReadAndSentAsText(t *testing.T) {
	const answer = `{"id":"m1","name":"Local","location":"local","location_suggested":"external","location_reason_code":"no_base_url"}`
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, answer)
			return
		}
		_, _ = io.WriteString(w, `{"models":[`+answer+`]}`)
	}))
	defer srv.Close()
	client, err := NewClient(ClientOptions{Host: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := client.Models.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Location != "local" || all[0].LocationSuggested != "external" || all[0].LocationReasonCode != "no_base_url" {
		t.Errorf("read %+v", all)
	}
	if _, err := client.Models.Create(context.Background(), ModelConnectionInput{Name: "Local", Location: "local"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, `"location":"local"`) {
		t.Errorf("sent %s", sent)
	}
}

func TestModelUsageKeepsAnUnknownCostApart(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"month":"2026-11","total":{"calls":2,"cost_usd":0},"other_agents":{"calls":1,"unpriced_tokens":9}}`)
	}))
	defer srv.Close()
	client, err := NewClient(ClientOptions{Host: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := client.Models.Usage(context.Background(), "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if query != "month=2026-11" || u.Total.CostUsd == nil || u.OtherAgents.CostUsd != nil || u.OtherAgents.UnpricedTokens != 9 {
		t.Errorf("%s: %+v %+v", query, u.Total, u.OtherAgents)
	}
}
