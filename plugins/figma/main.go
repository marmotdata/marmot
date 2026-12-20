package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/figma/figma"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   figma.Meta(),
		Source: &figma.Source{},
	})
}
