package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/fabric/fabric"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   fabric.Meta(),
		Source: &fabric.Source{},
	})
}
