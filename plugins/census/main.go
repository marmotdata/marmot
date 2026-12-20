package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/census/census"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   census.Meta(),
		Source: &census.Source{},
	})
}
