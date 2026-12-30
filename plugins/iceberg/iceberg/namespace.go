package iceberg

import (
	"context"
	"strings"
	"time"

	"github.com/apache/iceberg-go/table"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

func (s *Source) discoverNamespaces(ctx context.Context) ([]pluginsdk.Asset, map[string]table.Identifier, error) {
	var assets []pluginsdk.Asset
	nsMap := make(map[string]table.Identifier)

	if err := s.listNamespacesRecursive(ctx, nil, &assets, nsMap); err != nil {
		return nil, nil, err
	}

	return assets, nsMap, nil
}

func (s *Source) listNamespacesRecursive(ctx context.Context, parent table.Identifier, assets *[]pluginsdk.Asset, nsMap map[string]table.Identifier) error {
	namespaces, err := s.cat.ListNamespaces(ctx, parent)
	if err != nil {
		return err
	}

	for _, ns := range namespaces {
		nsPath := strings.Join(ns, ".")
		nsMap[nsPath] = ns

		if s.config.IncludeNamespaces {
			a, err := s.createNamespaceAsset(ctx, ns)
			if err != nil {
				log.Warn().Err(err).Str("namespace", nsPath).Msg("Failed to create namespace asset")
				continue
			}
			*assets = append(*assets, a)
		}

		if s.config.CatalogType != "glue" {
			if err := s.listNamespacesRecursive(ctx, ns, assets, nsMap); err != nil {
				log.Warn().Err(err).Str("namespace", nsPath).Msg("Failed to list child namespaces")
				s.notRead = append(s.notRead, s.notListedIn(ns, "Namespace", "child namespaces of some namespaces"))
			}
		}
	}

	return nil
}

func (s *Source) createNamespaceAsset(ctx context.Context, ns table.Identifier) (pluginsdk.Asset, error) {
	nsPath := strings.Join(ns, ".")
	metadata := map[string]interface{}{
		"namespace": nsPath,
	}

	var description *string
	props, err := s.cat.LoadNamespaceProperties(ctx, ns)
	if err != nil {
		log.Warn().Err(err).Str("namespace", nsPath).Msg("Failed to load namespace properties")
	} else {
		if loc, ok := props["location"]; ok {
			metadata["location"] = addressName(loc)
		}
		for k, v := range props {
			if k == "description" {
				desc := v
				description = &desc
				continue
			}
			if clean := cleanAddressesIn(v); clean != "" || v == "" {
				metadata["property."+k] = clean
			}
		}
	}

	mrnValue, previous := s.assetMRN("Namespace", ns)
	name := ns[len(ns)-1]
	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:         &name,
		MRN:          &mrnValue,
		PreviousMRNs: previous,
		Type:         "Namespace",
		Providers:    []string{"Iceberg"},
		Description:  description,
		Metadata:     metadata,
		Tags:         processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "Iceberg",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, nil
}
