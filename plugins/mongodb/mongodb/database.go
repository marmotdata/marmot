package mongodb

import (
	"context"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"go.mongodb.org/mongo-driver/bson"
)

// discoverDatabases returns one asset per database, with their sizes as asset.size_bytes statistics. A size is no metadata, because it moves with every write and would rewrite the asset on every run.
func (s *Source) discoverDatabases(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	dbs, err := s.client.ListDatabaseNames(timeoutCtx, bson.D{})
	if err != nil {
		return nil, nil, fmt.Errorf("listing database names: %w", err)
	}

	var assets []pluginsdk.Asset
	var statistics []pluginsdk.Statistic

	for _, dbName := range dbs {
		if s.config.ExcludeSystemDbs && (dbName == "admin" || dbName == "config" || dbName == "local") {
			continue
		}

		statsCtx, statsCancel := context.WithTimeout(ctx, 15*time.Second)
		dbStats := bson.M{}
		err := s.client.Database(dbName).RunCommand(statsCtx, bson.D{{Key: "dbStats", Value: 1}}).Decode(&dbStats)
		statsCancel()

		metadata := make(map[string]interface{})
		metadata["host"] = s.config.Host
		metadata["port"] = s.config.Port
		metadata["database"] = dbName

		if err == nil {
			if collections, ok := asInt64(dbStats["collections"]); ok {
				metadata["collection_count"] = collections
			}

			if views, ok := asInt64(dbStats["views"]); ok {
				metadata["view_count"] = views
			}

			if indexes, ok := asInt64(dbStats["indexes"]); ok {
				metadata["index_count"] = indexes
			}
		}

		mrnValue := assetMRN(s.config, "Database", dbName)
		if size, ok := asInt64(dbStats["dataSize"]); ok {
			statistics = append(statistics, pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.size_bytes", Value: float64(size)})
		}

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:      &dbName,
			MRN:       &mrnValue,
			Type:      "Database",
			Providers: []string{"MongoDB"},
			Metadata:  metadata,
			Tags:      processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "MongoDB",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})
	}

	return assets, statistics, nil
}
