package sqs

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A queue the login may list but not read is still there, so it is sent by its name.
func TestDiscoverSendsTheNameOfAQueueThatCannotBeRead(t *testing.T) {
	f := newFake()
	f.add("orders", 1, "")
	f.add("billing", 1, "")
	f.failOn["billing"] = apiErr("AccessDenied")
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	require.NoError(t, err)
	require.Len(t, res.Assets, 2)
	for _, a := range res.Assets {
		if *a.Name == "billing" {
			assert.Equal(t, "mrn://asset/queue/sqs/billing", *a.MRN)
			assert.Equal(t, "Queue", a.Type)
			assert.Empty(t, a.Metadata)
		}
	}

	f.failOn["orders"] = apiErr("AccessDenied")
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	require.Error(t, err, "a run that read no queue at all has read nothing")

	delete(f.failOn, "orders")
	f.failOn["billing"] = &types.QueueDoesNotExist{}
	res, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	require.NoError(t, err)
	assert.Len(t, res.Assets, 1, "one deleted during the run is gone")
}
