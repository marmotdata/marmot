package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/weaviate/weaviate"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   weaviate.Meta(),
		Source: &weaviate.Source{},
	})
}
