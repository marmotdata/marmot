package mongodb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// discoverDatabases returns one asset per database, with their sizes as asset.size_bytes statistics. A size is no metadata, because it moves with every write and would rewrite the asset on every run.
func (s *Source) discoverDatabases(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	dbs, err := s.client.ListDatabaseNames(timeoutCtx, bson.D{})
	if err != nil {
		return nil, nil, s.config.listingError(err)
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

// notAuthorized is the code a server that needs a login answers with to someone who gave none.
const notAuthorized = 13

// listingError says why the databases could not be listed. A server answers the connection's ping without a login, so this is the first place where a missing one shows.
func (c *Config) listingError(err error) error {
	var refused mongo.CommandError
	if errors.As(err, &refused) && refused.Code == notAuthorized {
		if c.User == "" && !strings.Contains(c.ConnectionURI, "@") {
			return fmt.Errorf("MongoDB would not list its databases, so a login is probably missing. Enter a user and password: %w", err)
		}
		return fmt.Errorf("MongoDB would not list its databases to this user. Give it a role that may read them, such as readAnyDatabase: %w", err)
	}
	return fmt.Errorf("listing the databases: %w", err)
}
