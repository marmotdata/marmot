package sharepoint

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// watchUntil runs a trigger until it has emitted n events or a second passed.
func watchUntil(t *testing.T, s *Source, trigger string, params map[string]any, n int) []pluginsdk.TriggerEvent {
	t.Helper()
	spec := TriggerSpecs()[0]
	if trigger == triggerChannelKeyword {
		spec = TriggerSpecs()[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var mu sync.Mutex
	var events []pluginsdk.TriggerEvent
	err := s.Watch(ctx, secretConfig(nil), trigger, params, func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		mu.Lock()
		defer mu.Unlock()
		events = append(events, checked)
		if len(events) >= n {
			cancel()
		}
		return nil
	})
	require.NoError(t, err)
	return events
}

func TestNewFileTrigger(t *testing.T) {
	f := newFake(t)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	polls := 0
	f.handle = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		switch {
		case r.URL.Path == "/v1.0/drives/"+testDrive+"/root/delta" && r.URL.Query().Get("page") == "2":
			writeJSON(w, 200, `{"value":[
				{"id":"01NEW0000001","name":"plan.docx","file":{"mimeType":"application/msword"},"createdDateTime":"`+future+`","createdBy":{"user":{"displayName":"Ana Lopez"}},"webUrl":"https://contoso.sharepoint.com/plan.docx"},
				{"id":"01NEW0000002","name":"gone.md","file":{},"deleted":{"state":"deleted"},"createdDateTime":"`+future+`"}],
				"@odata.deltaLink":"`+f.srv.URL+`/v1.0/drives/`+testDrive+`/root/delta?token=t1"}`)
		case r.URL.Path == "/v1.0/drives/"+testDrive+"/root/delta" && r.URL.Query().Get("token") == "latest":
			writeJSON(w, 200, `{"value":[],"@odata.deltaLink":"`+f.srv.URL+`/v1.0/drives/`+testDrive+`/root/delta?token=t1"}`)
		case r.URL.Path == "/v1.0/drives/"+testDrive+"/root/delta" && r.URL.Query().Get("token") == "t1":
			polls++
			if polls == 1 {
				// The first change poll pages once.
				writeJSON(w, 200, `{"value":[
					{"id":"01OLD0000001","name":"old.md","file":{},"createdDateTime":"2020-01-01T00:00:00Z"},
					{"id":"01FOLDERNEW1","name":"New","folder":{},"createdDateTime":"`+future+`"}],
					"@odata.nextLink":"`+f.srv.URL+`/v1.0/drives/`+testDrive+`/root/delta?token=t1&page=2"}`)
				return true
			}
			writeJSON(w, 200, `{"value":[],"@odata.deltaLink":"`+f.srv.URL+`/v1.0/drives/`+testDrive+`/root/delta?token=t1"}`)
		default:
			return false
		}
		return true
	}
	events := watchUntil(t, f.source(), triggerNewFile, map[string]any{"libraries": []string{testDrive}}, 1)
	require.Len(t, events, 1, "folders, deleted files and files from before the watch are not reported")
	ev := events[0]
	assert.Equal(t, kindFile, ev.Target.Kind)
	assert.Equal(t, testDrive, ev.Target.Namespace)
	assert.Equal(t, "01NEW0000001", ev.Target.Name)
	assert.Equal(t, "plan.docx", ev.Facts["name"])
	assert.Equal(t, "Ana Lopez", ev.Facts["created_by"])
	assert.Equal(t, conditionNewFile, ev.Facts["condition"])
}

func TestChannelKeywordTrigger(t *testing.T) {
	f := newFake(t)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	base := "/v1.0/teams/" + testTeam + "/channels/" + testChannel + "/messages/delta"
	f.handle = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != base {
			return false
		}
		if strings.HasPrefix(r.URL.Query().Get("$filter"), "lastModifiedDateTime gt ") {
			writeJSON(w, 200, `{"value":[
				{"id":"1","messageType":"message","createdDateTime":"`+future+`","body":{"contentType":"html","content":"<p>lunch?</p>"}},
				{"id":"2","messageType":"message","createdDateTime":"`+future+`","from":{"user":{"displayName":"Chen Wu"}},"body":{"contentType":"html","content":"<p>The <b>Orders Pipeline</b> failed again</p>"}},
				{"id":"3","messageType":"systemEventMessage","createdDateTime":"`+future+`","body":{"contentType":"html","content":"orders pipeline"}}],
				"@odata.deltaLink":"`+f.srv.URL+base+`?$deltatoken=d1"}`)
			return true
		}
		writeJSON(w, 200, `{"value":[{"id":"2","messageType":"message","createdDateTime":"`+future+`","body":{"contentType":"text","content":"orders pipeline edited"}}],"@odata.deltaLink":"`+f.srv.URL+base+`?$deltatoken=d1"}`)
		return true
	}
	events := watchUntil(t, f.source(), triggerChannelKeyword, map[string]any{"channels": []string{testTeam + "/" + testChannel}, "keywords": []string{"orders pipeline"}}, 2)
	require.Len(t, events, 1, "an edited message is reported once")
	ev := events[0]
	assert.Equal(t, "2", ev.Target.Name)
	assert.Equal(t, "orders pipeline", ev.Facts["keyword"])
	assert.Equal(t, "Chen Wu", ev.Facts["from"])
	assert.Equal(t, "The Orders Pipeline failed again", ev.Detail)
}

func TestTriggerRefusals(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), secretConfig(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = f.source().Watch(context.Background(), secretConfig(nil), triggerNewFile, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = f.source().Watch(context.Background(), secretConfig(nil), triggerChannelKeyword, map[string]any{"channels": []string{"x/y"}, "keywords": []string{"a"}}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))

	// A refused identity ends the watch rather than polling forever.
	f.on("GET /drives/"+testDrive+"/root/delta?token=latest", 403, `{"error":{"code":"accessDenied"}}`)
	err = f.source().Watch(context.Background(), secretConfig(nil), triggerNewFile, map[string]any{"libraries": []string{testDrive}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}
