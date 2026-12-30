package cmd

import (
	"context"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// countedPlugin is in the registry of a test binary that runs as Marmot.
const countedPlugin = "test-counted"

// countedSource finds as many assets as its pipeline's settings say, or never answers when they say to wait.
type countedSource struct{}

func (countedSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (countedSource) Discover(ctx context.Context, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	if config["wait"] == true {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	found := &plugin.DiscoveryResult{}
	count, _ := config["assets"].(float64)
	for i := range int(count) {
		name := fmt.Sprintf("%v-%06d", config["name"], i)
		mrn := "mrn://asset/table/postgresql/" + name
		found.Assets = append(found.Assets, asset.Asset{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}})
	}
	return found, nil
}
