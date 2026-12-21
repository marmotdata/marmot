package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/bookstack/bookstack"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   bookstack.Meta(),
		Source: &bookstack.Source{},
	})
}
