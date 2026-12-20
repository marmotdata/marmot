package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/spanner/spanner"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   spanner.Meta(),
		Source: &spanner.Source{},
	})
}
