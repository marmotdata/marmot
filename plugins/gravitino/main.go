package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/gravitino/gravitino"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   gravitino.Meta(),
		Source: &gravitino.Source{},
	})
}
