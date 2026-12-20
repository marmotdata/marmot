package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/datahub/datahub"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   datahub.Meta(),
		Source: &datahub.Source{},
	})
}
