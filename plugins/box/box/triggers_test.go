package box

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// watchFor runs a trigger for a short while and returns what it emitted.
func watchFor(t *testing.T, s *Source, trigger string, params map[string]any, d time.Duration) ([]pluginsdk.TriggerEvent, error) {
	t.Helper()
	spec := TriggerSpecs()[0]
	if trigger == triggerClassified {
		spec = TriggerSpecs()[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var mu sync.Mutex
	var events []pluginsdk.TriggerEvent
	err := s.Watch(ctx, ccgConfig(nil), trigger, params, func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		mu.Lock()
		defer mu.Unlock()
		events = append(events, checked)
		return nil
	})
	return events, err
}

// stream answers the event stream: the position for stream_position=now, then each page in turn at the positions after it, then nothing.
func (f *fake) stream(t *testing.T, wantType string, pages ...string) {
	f.handle = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != "/2.0/events" {
			return false
		}
		assert.Equal(t, wantType, r.URL.Query().Get("stream_type"))
		pos := r.URL.Query().Get("stream_position")
		if pos == "now" {
			writeJSON(w, 200, `{"chunk_size":0,"next_stream_position":1000,"entries":[]}`)
			return true
		}
		for i := range pages {
			if pos == positions[i] {
				writeJSON(w, 200, `{"chunk_size":1,"next_stream_position":"`+positions[i+1]+`","entries":[`+pages[i]+`]}`)
				return true
			}
		}
		writeJSON(w, 200, `{"chunk_size":0,"next_stream_position":"`+pos+`","entries":[]}`)
		return true
	}
}

var positions = []string{"1000", "1001", "1002", "1003"}

func TestFileUploadedTrigger(t *testing.T) {
	f := newFake(t)
	f.toolFile()
	upload := `{"type":"event","event_id":"e1","event_type":"ITEM_UPLOAD","created_at":"2026-12-20T10:00:00-08:00",
		"created_by":{"type":"user","name":"Ana Lopez","login":"` + trapEmail + `"},
		"source":{"type":"file","id":"400","name":"acme-msa.pdf","path_collection":{"entries":[{"id":"0","name":"All Files"},{"id":"100","name":"Finance"},{"id":"200","name":"Contracts"}]}}}`
	elsewhere := `{"type":"event","event_id":"e2","event_type":"ITEM_UPLOAD","created_at":"2026-12-20T10:01:00Z",
		"source":{"type":"file","id":"900","name":"hr.pdf","path_collection":{"entries":[{"id":"0","name":"All Files"},{"id":"999","name":"HR"}]}}}`
	comment := `{"type":"event","event_id":"e3","event_type":"COMMENT_CREATE","created_at":"2026-12-20T10:02:00Z","source":{"type":"comment","id":"5","message":"secret"}}`
	// Box may deliver an event twice; the duplicate is dropped.
	f.stream(t, "all", upload+","+elsewhere, comment+","+upload)
	events, err := watchFor(t, f.source(), triggerUploaded, map[string]any{"folders": []string{"100"}}, 300*time.Millisecond)
	require.NoError(t, err)
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindFile, Namespace: "100", Name: "400"}, ev.Target)
	assert.Equal(t, map[string]any{"condition": conditionUploaded, "file_id": "400", "folder_id": "100", "name": "acme-msa.pdf", "url": "https://app.box.com/file/400"}, ev.Facts)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerUploaded, "e1"), ev.Fingerprint)
	assert.Equal(t, time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC), ev.ObservedAt.UTC())
	assert.False(t, f.saw("GET /2.0/files/900"), "a file outside the watched folders whose folders the event gave is not read")
}

func TestFileClassifiedTriggerEnterpriseStream(t *testing.T) {
	f := newFake(t)
	f.toolFile()
	f.on("GET /2.0/files/401?fields="+fileFields, 200, `{"type":"file","id":"401","name":"plain.txt",
		"path_collection":{"entries":[{"id":"0","name":"All Files"},{"id":"100","name":"Finance"}]}}`)
	classified := `{"type":"event","event_id":"a1","event_type":"METADATA_INSTANCE_CREATE","created_at":"2026-12-20T10:00:00Z",
		"source":{"item_type":"file","item_id":"400","item_name":"acme-msa.pdf","parent":{"type":"folder","id":"200","name":"Contracts"}}}`
	again := `{"type":"event","event_id":"a2","event_type":"METADATA_INSTANCE_UPDATE","created_at":"2026-12-20T10:05:00Z",
		"source":{"item_type":"file","item_id":"400","item_name":"acme-msa.pdf","parent":{"type":"folder","id":"200"}}}`
	unlabelled := `{"type":"event","event_id":"a3","event_type":"METADATA_INSTANCE_CREATE","created_at":"2026-12-20T10:06:00Z",
		"source":{"item_type":"file","item_id":"401","item_name":"plain.txt","parent":{"type":"folder","id":"100"}}}`
	f.stream(t, "admin_logs_streaming", classified, again+","+unlabelled)
	events, err := watchFor(t, f.source(), triggerClassified, map[string]any{"folders": []string{"100"}, "stream": "enterprise"}, 300*time.Millisecond)
	require.NoError(t, err)
	require.Len(t, events, 1, "a metadata event that leaves the label as it was, or a file with no label, does not fire")
	assert.Equal(t, "Confidential", events[0].Facts["classification"])
	assert.Equal(t, conditionClassified, events[0].Facts["condition"])
	assert.Equal(t, "100", events[0].Facts["folder_id"])
	for _, r := range f.requests {
		if len(r) > 15 && r[:15] == "GET /2.0/events" && r != "GET /2.0/events?limit=500&stream_position=now&stream_type=admin_logs_streaming" {
			assert.Contains(t, r, "event_type=METADATA_INSTANCE_CREATE%2CMETADATA_INSTANCE_UPDATE")
		}
	}
}

func TestTriggerRefusals(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), ccgConfig(nil), "file_deleted", map[string]any{"folders": []string{"1"}}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = f.source().Watch(context.Background(), ccgConfig(nil), triggerUploaded, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))

	// Box refusing the plugin's identity ends the watch; polling again would not fix it.
	f.on("GET /2.0/events?limit=500&stream_position=now&stream_type=all", 403, `{"type":"error","status":403,"code":"forbidden"}`)
	_, err = watchFor(t, f.source(), triggerUploaded, map[string]any{"folders": []string{"100"}}, time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}
