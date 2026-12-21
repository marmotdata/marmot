package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/dataplex/dataplex"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   dataplex.Meta(),
		Source: &dataplex.Source{},
	})
}
