package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/atlas/atlas"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   atlas.Meta(),
		Source: &atlas.Source{},
	})
}
