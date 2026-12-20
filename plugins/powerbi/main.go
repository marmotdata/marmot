package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/powerbi/powerbi"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   powerbi.Meta(),
		Source: &powerbi.Source{},
	})
}
