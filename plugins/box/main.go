package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/box/box"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   box.Meta(),
		Source: &box.Source{},
	})
}
