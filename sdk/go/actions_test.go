package marmot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// What is on is replaced whole, so switching everything off must still send both lists rather than null.
func TestPipelineToolsSetSendsBothLists(t *testing.T) {
	var sent map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/pipeline-tools/p1" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"pipeline_id":"p1","can_switch_on":{"allowed":true}}`)
	}))
	defer srv.Close()
	client, err := NewClient(ClientOptions{Host: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.PipelineTools.Set(context.Background(), "p1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(sent["tools"]) != "[]" || string(sent["triggers"]) != "{}" {
		t.Errorf("sent %s", sent)
	}
	if got.CanSwitchOn == nil || !got.CanSwitchOn.Allowed {
		t.Errorf("can_switch_on = %+v", got.CanSwitchOn)
	}
}
