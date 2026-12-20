package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/neo4j/neo4j"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   neo4j.Meta(),
		Source: &neo4j.Source{},
	})
}
