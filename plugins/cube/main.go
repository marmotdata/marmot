package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/cube/cube"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   cube.Meta(),
		Source: &cube.Source{},
	})
}
