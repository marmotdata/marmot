package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/discourse/discourse"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   discourse.Meta(),
		Source: &discourse.Source{},
	})
}
