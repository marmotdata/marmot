package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/clickup/clickup"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   clickup.Meta(),
		Source: &clickup.Source{},
	})
}
