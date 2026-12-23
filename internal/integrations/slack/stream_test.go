package slack

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chat/stream"
)

// quick is the client with edits close together, so that a test need not wait for Slack's pace.
type quick struct{ *Client }

func (q quick) Limits() chat.Limits {
	l := q.Client.Limits()
	l.EditInterval = 5 * time.Millisecond
	return l
}

func TestAnAnswerIsStreamedThroughEdits(t *testing.T) {
	api, _, c := fake(t)
	ctx := context.Background()
	s, err := stream.Start(ctx, stream.Config{Platform: quick{c}, Creds: creds(), To: chat.Target{ChannelID: "C01", ThreadID: "1.1"}})
	require.NoError(t, err)
	assert.Equal(t, "Working on it", body(t, api.Requests("/chat.postMessage")[0])["text"])
	api.Next("/chat.update", chattest.TooMany(300*time.Millisecond))
	s.Text("The orders table")
	refused := api.WaitRequests(t, "/chat.update", 1)[0]
	s.Text(" has 12 columns.")
	next := api.WaitRequests(t, "/chat.update", 2)[1]
	assert.GreaterOrEqual(t, next.At.Sub(refused.At), 300*time.Millisecond, "Retry-After is waited out")
	assert.Equal(t, "The orders table has 12 columns.", body(t, next)["text"], "and the newest text goes out")
	require.NoError(t, s.Finish(ctx, change()))
	posts := api.Requests("/chat.postMessage")
	require.Len(t, posts, 2)
	assert.Equal(t, "1.1", body(t, posts[1])["thread_ts"], "the card is in the thread as well")
}
