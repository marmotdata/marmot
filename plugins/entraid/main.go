package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/entraid/entraid"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   entraid.Meta(),
		Source: &entraid.Source{},
	})
}
