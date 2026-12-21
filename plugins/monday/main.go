package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/monday/monday"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   monday.Meta(),
		Source: &monday.Source{},
	})
}
