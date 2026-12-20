package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/outline/outline"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   outline.Meta(),
		Source: &outline.Source{},
	})
}
