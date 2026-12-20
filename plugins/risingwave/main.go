package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/risingwave/risingwave"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   risingwave.Meta(),
		Source: &risingwave.Source{},
	})
}
