package iceberg

import (
	"github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/table"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// notListed says that a run could not list the assets of a type, everywhere or under one asset, so that Marmot keeps the ones earlier runs found instead of taking them for removed. Marmot says so once a run for each reason, and only when it had any.
func notListed(under, assetType, what string) pluginsdk.NotRead {
	return pluginsdk.NotRead{Under: under, Type: assetType, Reason: "The " + what + " could not be listed. The login may lack the right to list them."}
}

// notListedIn is notListed for one namespace.
func (s *Source) notListedIn(ns table.Identifier, assetType, what string) pluginsdk.NotRead {
	under, _ := s.assetMRN("Namespace", ns)
	return notListed(under, assetType, what)
}

// listedAsset is a table or view the catalog lists but whose details could not be read. It is sent by name, since what a run leaves out is taken for removed, and the next run that can read it fills in the rest.
func (s *Source) listedAsset(assetType string, ident table.Identifier) pluginsdk.Asset {
	name := catalog.ObjectNameFromIdent(ident)
	mrnValue, previous := s.assetMRN(assetType, ident)
	metadata := map[string]any{"namespace": namespacePath(ident)}
	return pluginsdk.Asset{
		Name:         &name,
		MRN:          &mrnValue,
		PreviousMRNs: previous,
		Type:         assetType,
		Providers:    []string{"Iceberg"},
		Metadata:     metadata,
		Tags:         pluginsdk.InterpolateTags(s.config.Tags, metadata),
	}
}
