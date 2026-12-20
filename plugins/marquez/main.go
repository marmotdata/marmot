package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/marquez/marquez"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   marquez.Meta(),
		Source: &marquez.Source{},
	})
}
