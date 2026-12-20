package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/tableau/tableau"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   tableau.Meta(),
		Source: &tableau.Source{},
	})
}
