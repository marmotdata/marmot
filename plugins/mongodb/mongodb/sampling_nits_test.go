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

// collectionDoc is a listCollections entry for a plain collection.
func collectionDoc(name string) bson.D {
	return bson.D{{Key: "name", Value: name}, {Key: "type", Value: "collection"}, {Key: "options", Value: bson.D{}}}
}

// TestIndexesTextAndZeroTTL checks a text index names the fields from its weights rather than its internal _fts and _ftsx keys, and a TTL index that expires documents at their date (expireAfterSeconds 0) keeps its ttl.
func TestIndexesTextAndZeroTTL(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("indexes", func(mt *mtest.T) {
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, "shop.$cmd.listCollections", mtest.FirstBatch, collectionDoc("articles")),
			bson.D{{Key: "ok", Value: 1}},
			mtest.CreateCursorResponse(0, "shop.articles", mtest.FirstBatch,
				bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "_fts", Value: "text"}, {Key: "_ftsx", Value: int32(1)}}}, {Key: "name", Value: "title_text_body_text"},
					{Key: "weights", Value: bson.D{{Key: "body", Value: int32(1)}, {Key: "title", Value: int32(10)}}}},
				bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "expires_at", Value: int32(1)}}}, {Key: "name", Value: "expires_at_1"}, {Key: "expireAfterSeconds", Value: int32(0)}},
			),
		)
		s := &Source{}
		_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost", "sample_schema": false})
		require.NoError(mt, err)
		s.client = mt.Client
		assets, _, err := s.discoverCollections(context.Background(), "shop")
		require.NoError(mt, err)
		require.Len(mt, assets, 1)
		assert.JSONEq(mt, `[
			{"name":"title_text_body_text","fields":"body:text,title:text"},
			{"name":"expires_at_1","fields":"expires_at:1","ttl":0}
		]`, assets[0].Schema["indexes"])
	})
}

// TestSamplingKeepsWhatWasReadWhenCutShort checks a sample that stops part way, as when the sampling timeout ends a whole-collection read, keeps the columns of the documents already read.
func TestSamplingKeepsWhatWasReadWhenCutShort(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("cut short", func(mt *mtest.T) {
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, "shop.$cmd.listCollections", mtest.FirstBatch, collectionDoc("events")),
			bson.D{{Key: "ok", Value: 1}},
			// The first batch arrives with more to come; the next batch fails as an expired operation would.
			mtest.CreateCursorResponse(42, "shop.events", mtest.FirstBatch, bson.D{{Key: "_id", Value: int32(1)}, {Key: "kind", Value: "login"}}),
			mtest.CreateCommandErrorResponse(mtest.CommandError{Code: 50, Name: "MaxTimeMSExpired", Message: "operation exceeded time limit"}),
		)
		s := &Source{}
		_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost", "sample_size": -1, "include_indexes": false})
		require.NoError(mt, err)
		s.client = mt.Client
		assets, _, err := s.discoverCollections(context.Background(), "shop")
		require.NoError(mt, err)
		require.Len(mt, assets, 1)
		assert.JSONEq(mt, `[
			{"column_name":"_id","data_type":"int","is_nullable":false,"is_primary_key":true},
			{"column_name":"kind","data_type":"string","is_nullable":false}
		]`, assets[0].Schema["columns"])
		assert.Equal(mt, true, assets[0].Metadata["schema_sample_incomplete"])
	})
}

// TestSamplingCapsColumns checks a map-like collection keeps at most max_columns columns, in name order, and notes how many fields the sample held.
func TestSamplingCapsColumns(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("cap", func(mt *mtest.T) {
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, "shop.$cmd.listCollections", mtest.FirstBatch, collectionDoc("metrics")),
			bson.D{{Key: "ok", Value: 1}},
			mtest.CreateCursorResponse(0, "shop.metrics", mtest.FirstBatch,
				bson.D{{Key: "_id", Value: int32(1)}, {Key: "a", Value: int32(1)}, {Key: "b", Value: int32(2)}, {Key: "c", Value: int32(3)}}),
		)
		s := &Source{}
		_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost", "max_columns": 2, "include_indexes": false})
		require.NoError(mt, err)
		s.client = mt.Client
		assets, _, err := s.discoverCollections(context.Background(), "shop")
		require.NoError(mt, err)
		require.Len(mt, assets, 1)
		assert.JSONEq(mt, `[
			{"column_name":"_id","data_type":"int","is_nullable":false,"is_primary_key":true},
			{"column_name":"a","data_type":"int","is_nullable":false}
		]`, assets[0].Schema["columns"])
		assert.Equal(mt, true, assets[0].Metadata["schema_truncated"])
		assert.EqualValues(mt, 4, assets[0].Metadata["schema_field_count"])
	})
}

// TestValidateMaxColumnsDefault checks max_columns defaults to 500, as documented.
func TestValidateMaxColumnsDefault(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"})
	require.NoError(t, err)
	assert.Equal(t, 500, s.config.MaxColumns)
}
