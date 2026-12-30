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

// TestDiscoverCollectionsSamplesSchemaAndRecordsIndexes runs discoverCollections against a mock server and checks a collection gets its indexes and the columns inferred from its sampled documents, in name order with each field's types and whether any document lacks it.
func TestDiscoverCollectionsSamplesSchemaAndRecordsIndexes(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("collection", func(mt *mtest.T) {
		mt.AddMockResponses(
			mtest.CreateCursorResponse(0, "shop.$cmd.listCollections", mtest.FirstBatch, bson.D{{Key: "name", Value: "customers"}, {Key: "type", Value: "collection"}, {Key: "options", Value: bson.D{}}}),
			bson.D{{Key: "ok", Value: 1}, {Key: "size", Value: int32(120)}, {Key: "count", Value: int32(3)}},
			// The sample: a nested document, a field one document lacks, one with a null and one seen with two types.
			mtest.CreateCursorResponse(0, "shop.customers", mtest.FirstBatch,
				bson.D{{Key: "_id", Value: int32(1)}, {Key: "name", Value: "Ada"}, {Key: "address", Value: bson.D{{Key: "city", Value: "London"}}}, {Key: "score", Value: int32(5)}},
				bson.D{{Key: "_id", Value: int32(2)}, {Key: "name", Value: "Grace"}, {Key: "address", Value: bson.D{{Key: "city", Value: nil}}}, {Key: "score", Value: 4.5}},
				bson.D{{Key: "_id", Value: int32(3)}, {Key: "name", Value: "Linus"}, {Key: "address", Value: bson.D{{Key: "city", Value: "Helsinki"}}}, {Key: "tags", Value: bson.A{"a"}}, {Key: "score", Value: int32(3)}},
			),
			mtest.CreateCursorResponse(0, "shop.customers", mtest.FirstBatch,
				bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "_id", Value: int32(1)}}}, {Key: "name", Value: "_id_"}},
				bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "name", Value: int32(1)}, {Key: "score", Value: int32(-1)}}}, {Key: "name", Value: "name_1_score_-1"}, {Key: "unique", Value: true}, {Key: "sparse", Value: true}},
				bson.D{{Key: "v", Value: int32(2)}, {Key: "key", Value: bson.D{{Key: "created", Value: int32(1)}}}, {Key: "name", Value: "created_1"}, {Key: "expireAfterSeconds", Value: int32(3600)}},
			),
		)

		s := &Source{}
		_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"})
		require.NoError(mt, err)
		s.client = mt.Client

		assets, statistics, err := s.discoverCollections(context.Background(), "shop")
		require.NoError(mt, err)
		require.Len(mt, assets, 1)
		assert.NotContains(mt, assets[0].Metadata, "size")
		assert.Equal(mt, []pluginsdk.Statistic{{AssetMRN: *assets[0].MRN, MetricName: "asset.size_bytes", Value: 120}}, statistics)
		assert.JSONEq(mt, `[
			{"column_name":"_id","data_type":"int","is_nullable":false,"is_primary_key":true},
			{"column_name":"address","data_type":"object","is_nullable":false},
			{"column_name":"address.city","data_type":"string","is_nullable":true},
			{"column_name":"name","data_type":"string","is_nullable":false},
			{"column_name":"score","data_type":"double|int","is_nullable":false},
			{"column_name":"tags","data_type":"array","is_nullable":true}
		]`, assets[0].Schema["columns"])
		assert.JSONEq(mt, `[
			{"name":"_id_","fields":"_id:1","unique":true},
			{"name":"name_1_score_-1","fields":"name:1,score:-1","unique":true,"sparse":true},
			{"name":"created_1","fields":"created:1","ttl":3600}
		]`, assets[0].Schema["indexes"])
	})
}

// TestValidateSampleSize checks sample_size defaults to 1000 documents, as documented, and -1 samples the whole collection.
func TestValidateSampleSize(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"})
	require.NoError(t, err)
	assert.EqualValues(t, 1000, s.sampleSize)
	_, err = s.Validate(pluginsdk.RawConfig{"host": "localhost", "sample_size": -1})
	require.NoError(t, err)
	assert.EqualValues(t, 0, s.sampleSize)
}
