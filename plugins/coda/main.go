package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/coda/coda"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   coda.Meta(),
		Source: &coda.Source{},
	})
}
