package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/unraid/unraid"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   unraid.Meta(),
		Source: &unraid.Source{},
	})
}
