package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/qdrant/qdrant"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   qdrant.Meta(),
		Source: &qdrant.Source{},
	})
}
