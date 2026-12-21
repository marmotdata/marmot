package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/wikijs/wikijs"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   wikijs.Meta(),
		Source: &wikijs.Source{},
	})
}
