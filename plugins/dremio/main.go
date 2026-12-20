package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/dremio/dremio"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   dremio.Meta(),
		Source: &dremio.Source{},
	})
}
