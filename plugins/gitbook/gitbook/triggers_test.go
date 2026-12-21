package gitbook

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestWatchPageChangedFiresOncePerRevision(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	revisions := []string{"rev1", "rev2", "rev2", "rev3"}
	poll := 0
	f.routes["/spaces/sp1/revisions/rev2/changes"] = map[string]any{"changes": []any{
		map[string]any{"type": "page_edited", "page": map[string]any{"id": "p1", "type": "document", "title": "Welcome"}, "attributes": map[string]any{}},
		map[string]any{"type": "page_created", "page": map[string]any{"id": "p5", "type": "document", "title": "New"}},
		map[string]any{"type": "page_moved", "page": map[string]any{"id": "p1", "type": "document", "title": "Welcome"}},
		map[string]any{"type": "file_created", "file": map[string]any{"id": "f1"}},
	}, "more": 0}
	f.routes["/spaces/sp1/revisions/rev3/changes"] = map[string]any{"changes": []any{
		map[string]any{"type": "page_deleted", "page": map[string]any{"id": "p2", "type": "document", "title": "Setup"}},
	}, "more": 12}
	f.before = func(path string) {
		if path != "/spaces/sp1" {
			return
		}
		if poll >= len(revisions) {
			cancel()
			return
		}
		sp := f.routes["/spaces/sp1"].(map[string]any)
		sp["revision"] = revisions[poll]
		poll++
	}
	var events []pluginsdk.TriggerEvent
	s := f.source()
	s.watchInterval = time.Millisecond
	err := s.Watch(ctx, f.config(nil), triggerPageChanged, map[string]any{"spaces": []string{"sp1"}}, func(e pluginsdk.TriggerEvent) error {
		events = append(events, e)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, events, 2, "the first revision is only recorded and an unchanged one fires nothing")
	assert.Equal(t, int64(2), events[0].Facts["changed_pages"], "p1 counts once; a file is not a page")
	assert.Equal(t, "rev2", events[0].Facts["revision_id"])
	assert.Equal(t, "rev1", events[0].Facts["previous_revision"])
	assert.Equal(t, "Handbook", events[0].Facts["title"])
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerPageChanged, "sp1", "rev2"), events[0].Fingerprint)
	assert.Equal(t, int64(1), events[1].Facts["changed_pages"])
	assert.Equal(t, int64(12), events[1].Facts["more_changes"])
	assert.Equal(t, kindSpace, events[1].Target.Kind)
	for _, p := range f.paths() {
		assert.NotContains(t, p, "/content", "the trigger never reads page text")
	}
}

func TestWatchStopsWhenTheTokenIsRefused(t *testing.T) {
	f := newFake(t)
	f.fail["/spaces/sp1"] = []int{401}
	s := f.source()
	s.watchInterval = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.Watch(ctx, f.config(nil), triggerPageChanged, map[string]any{"spaces": []string{"sp1"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestWatchRefusesBadParams(t *testing.T) {
	f := newFake(t)
	s := f.source()
	err := s.Watch(context.Background(), f.config(nil), triggerPageChanged, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), triggerPageChanged, map[string]any{"spaces": []string{"../x"}}, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, code(err))
}
