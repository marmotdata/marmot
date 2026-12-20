package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/googleworkspace/googleworkspace"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   googleworkspace.Meta(),
		Source: &googleworkspace.Source{},
	})
}
