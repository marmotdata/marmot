package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/airbyte/airbyte"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   airbyte.Meta(),
		Source: &airbyte.Source{},
	})
}
