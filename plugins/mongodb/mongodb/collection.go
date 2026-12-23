package mongodb

import (
	"context"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func (s *Source) discoverCollections(ctx context.Context, dbName string) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	db := s.client.Database(dbName)

	filter := bson.D{}
	collOptions := options.ListCollections().SetNameOnly(false)
	cursor, err := db.ListCollections(timeoutCtx, filter, collOptions)
	if err != nil {
		return nil, nil, fmt.Errorf("listing collections in %s: %w", dbName, err)
	}
	defer cursor.Close(ctx)

	var assets []pluginsdk.Asset
	var statistics []pluginsdk.Statistic

	for cursor.Next(timeoutCtx) {
		var collInfo struct {
			Name    string `bson:"name"`
			Type    string `bson:"type"`
			Options bson.M `bson:"options"`
			Info    bson.M `bson:"info"`
			IdIndex bson.D `bson:"idIndex"`
		}

		if err := cursor.Decode(&collInfo); err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to decode collection info")
			continue
		}

		collName := collInfo.Name

		if strings.HasPrefix(collName, "system.") {
			continue
		}

		isView := collInfo.Type == "view"
		if isView && !s.config.IncludeViews {
			continue
		}

		metadata := make(map[string]interface{})
		metadata["host"] = s.config.Host
		metadata["port"] = s.config.Port
		metadata["database"] = dbName
		metadata["collection"] = collName
		metadata["object_type"] = collInfo.Type

		statsCtx, statsCancel := context.WithTimeout(ctx, 10*time.Second)
		collStats := bson.M{}
		err := db.RunCommand(statsCtx, bson.D{{Key: "collStats", Value: collName}}).Decode(&collStats)
		statsCancel()

		if err == nil {
			if count, ok := asInt64(collStats["count"]); ok {
				metadata["document_count"] = count
			}

			if capped, ok := collStats["capped"].(bool); ok && capped {
				metadata["capped"] = true
				if maxSize, ok := asInt64(collStats["maxSize"]); ok {
					metadata["max_size"] = maxSize
				}
			} else {
				metadata["capped"] = false
			}

			if _, ok := collStats["wiredTiger"].(bson.M); ok {
				metadata["storage_engine"] = "wiredTiger"
			} else if _, ok := collStats["inMemory"].(bson.M); ok {
				metadata["storage_engine"] = "inMemory"
			}

			if sharded, ok := collStats["sharded"].(bool); ok && sharded {
				metadata["sharding_enabled"] = true
				if shardKey, ok := collInfo.Options["shardKey"].(bson.D); ok {
					metadata["shard_key"] = shardKeyToString(shardKey)
				}
			} else {
				metadata["sharding_enabled"] = false
			}
		}

		if validationInfo, ok := collInfo.Options["validator"].(bson.M); ok {
			if _, ok := validationInfo["$jsonSchema"].(bson.M); ok {
				if level, ok := collInfo.Options["validationLevel"].(string); ok {
					metadata["validation_level"] = level
				}
				if action, ok := collInfo.Options["validationAction"].(string); ok {
					metadata["validation_action"] = action
				}
			}
		}

		if isView {
			if viewOn, ok := collInfo.Options["viewOn"].(string); ok {
				metadata["view_on"] = viewOn
			}
			if pipeline := viewPipelineJSON(cursor.Current); pipeline != "" {
				metadata["pipeline"] = pipeline
			}
		}

		var assetType string
		var assetDesc string

		if isView {
			assetType = "View"
			assetDesc = fmt.Sprintf("MongoDB view %s.%s", dbName, collName)
		} else {
			assetType = "Collection"
			assetDesc = fmt.Sprintf("MongoDB collection %s.%s", dbName, collName)
		}

		mrnValue := assetMRN(s.config, assetType, dbName, collName)
		if size, ok := asInt64(collStats["size"]); ok {
			statistics = append(statistics, pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.size_bytes", Value: float64(size)})
		}
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		asset := pluginsdk.Asset{
			Name:        &collName,
			MRN:         &mrnValue,
			Type:        assetType,
			Providers:   []string{"MongoDB"},
			Description: &assetDesc,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "MongoDB",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		}
		if !isView {
			s.describeCollection(ctx, db.Collection(collName), &asset)
		}
		assets = append(assets, asset)
	}

	if err := cursor.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating collections in %s: %w", dbName, err)
	}

	return assets, statistics, nil
}

// asInt64 normalizes the numeric BSON types collStats/dbStats return
// (int32, int64, or double, depending on server version and value size)
// to int64.
func asInt64(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	}
	return 0, false
}

func shardKeyToString(shardKey bson.D) string {
	var parts []string
	for _, elem := range shardKey {
		parts = append(parts, fmt.Sprintf("%s:%d", elem.Key, elem.Value))
	}
	return strings.Join(parts, ",")
}

// viewPipelineJSON is a view's aggregation pipeline from its listCollections document as relaxed extended JSON, read from the raw document so every stage keeps its keys in their defined order; it is empty when the document has no pipeline.
func viewPipelineJSON(raw bson.Raw) string {
	value, err := raw.LookupErr("options", "pipeline")
	if err != nil {
		return ""
	}
	stages, ok := value.ArrayOK()
	if !ok {
		return ""
	}
	values, err := stages.Values()
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(values))
	for _, v := range values {
		doc, ok := v.DocumentOK()
		if !ok {
			return ""
		}
		stageJSON, err := bson.MarshalExtJSON(doc, false, false)
		if err != nil {
			return ""
		}
		parts = append(parts, string(stageJSON))
	}
	return "[" + strings.Join(parts, ",") + "]"
}
