package mongodb

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// TestValidateAppliesDocumentedDefaults checks every option documented as true is on when its key is absent and off when set false, and sample_size defaults to 1000; Discover takes its config from Validate.
func TestValidateAppliesDocumentedDefaults(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"})
	require.NoError(t, err)
	c := s.config
	for name, v := range map[string]bool{
		"tls": c.TLS, "include_databases": c.IncludeDatabases, "include_collections": c.IncludeCollections, "include_views": c.IncludeViews,
		"include_indexes": c.IncludeIndexes, "sample_schema": c.SampleSchema, "use_random_sampling": c.UseRandomSampling, "exclude_system_dbs": c.ExcludeSystemDbs,
	} {
		assert.True(t, v, "%s should default to true", name)
	}
	assert.Equal(t, 1000, c.SampleSize)

	raw := pluginsdk.RawConfig{"host": "localhost", "sample_size": -1}
	for _, key := range []string{"tls", "include_databases", "include_collections", "include_views", "include_indexes", "sample_schema", "use_random_sampling", "exclude_system_dbs"} {
		raw[key] = false
	}
	_, err = s.Validate(raw)
	require.NoError(t, err)
	c = s.config
	assert.False(t, c.TLS || c.IncludeDatabases || c.IncludeCollections || c.IncludeViews || c.IncludeIndexes || c.SampleSchema || c.UseRandomSampling || c.ExcludeSystemDbs, "explicit false values should be kept")
	assert.Equal(t, -1, c.SampleSize)
}

// TestViewPipelineJSON checks a view's pipeline is stored as relaxed extended JSON with every stage and its keys in their defined order.
func TestViewPipelineJSON(t *testing.T) {
	doc, err := bson.Marshal(bson.D{
		{Key: "name", Value: "customer_names"},
		{Key: "type", Value: "view"},
		{Key: "options", Value: bson.D{
			{Key: "viewOn", Value: "customers"},
			{Key: "pipeline", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "active", Value: true}}}},
				bson.D{{Key: "$project", Value: bson.D{{Key: "name", Value: 1}, {Key: "email", Value: 1}, {Key: "_id", Value: 0}}}},
			}},
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, `[{"$match":{"active":true}},{"$project":{"name":1,"email":1,"_id":0}}]`, viewPipelineJSON(doc))
	assert.Equal(t, "", viewPipelineJSON(mustMarshal(t, bson.D{{Key: "name", Value: "orders"}})))
}

func mustMarshal(t *testing.T, d bson.D) bson.Raw {
	t.Helper()
	raw, err := bson.Marshal(d)
	require.NoError(t, err)
	return raw
}

// TestDiscoverCollectionsStoresViewPipeline runs discoverCollections against a mock server whose listCollections returns a view, so the pipeline stored is the one the discovery path builds, every stage with its keys in their defined order.
func TestDiscoverCollectionsStoresViewPipeline(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("view", func(mt *mtest.T) {
		view := bson.D{
			{Key: "name", Value: "customer_names"},
			{Key: "type", Value: "view"},
			{Key: "options", Value: bson.D{
				{Key: "viewOn", Value: "customers"},
				{Key: "pipeline", Value: bson.A{
					bson.D{{Key: "$match", Value: bson.D{{Key: "active", Value: true}}}},
					bson.D{{Key: "$project", Value: bson.D{{Key: "name", Value: 1}, {Key: "email", Value: 1}, {Key: "_id", Value: 0}}}},
				}},
			}},
		}
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, "shop.$cmd.listCollections", mtest.FirstBatch, view),
			// A view has no collStats, as on a real server.
			mtest.CreateCommandErrorResponse(mtest.CommandError{Code: 166, Name: "CommandNotSupportedOnView", Message: "namespace is a view"}),
		)

		s := &Source{}
		_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"})
		require.NoError(mt, err)
		s.client = mt.Client

		assets, _, err := s.discoverCollections(context.Background(), "shop")
		require.NoError(mt, err)
		require.Len(mt, assets, 1)
		assert.Equal(mt, "View", assets[0].Type)
		assert.Equal(mt, `[{"$match":{"active":true}},{"$project":{"name":1,"email":1,"_id":0}}]`, assets[0].Metadata["pipeline"])
	})
}
