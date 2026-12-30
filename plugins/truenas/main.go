package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/truenas/truenas"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   truenas.Meta(),
		Source: &truenas.Source{},
	})
}
