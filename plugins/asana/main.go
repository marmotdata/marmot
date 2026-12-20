package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/asana/asana"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   asana.Meta(),
		Source: &asana.Source{},
	})
}
