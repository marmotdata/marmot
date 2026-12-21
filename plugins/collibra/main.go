package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/collibra/collibra"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   collibra.Meta(),
		Source: &collibra.Source{},
	})
}
