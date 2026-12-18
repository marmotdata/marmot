// Command fixture is a small community plugin for the tests of approving and running one: it reports one table, and reads the file its path setting names when there is one, and with wait set takes a minute.
package main

import (
	"context"
	_ "embed"
	"os"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

//go:embed marmot-plugin.yaml
var manifest []byte

type source struct{}

func (source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	return raw, nil
}

func (source) Discover(_ context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// wait keeps a run going, for the tests that stop a running plugin.
	if wait, _ := raw["wait"].(bool); wait {
		time.Sleep(time.Minute)
	}
	name, mrn, description := "orders", "mrn://table/warehouse/orders", "Orders placed in the shop"
	if path, _ := raw["path"].(string); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		description = string(data)
	}
	return &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"Warehouse"}, Description: &description}}}, nil
}

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta: pluginsdk.Meta{
			ID:            "warehouse",
			MarmotVersion: ">=0.1.0",
		},
		Source:   source{},
		Manifest: manifest,
	})
}
