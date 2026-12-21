package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/atlan/atlan"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   atlan.Meta(),
		Source: &atlan.Source{},
	})
}
