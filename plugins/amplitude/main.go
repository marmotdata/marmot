package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/amplitude/amplitude"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   amplitude.Meta(),
		Source: &amplitude.Source{},
	})
}
