package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/smartsheet/smartsheet"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   smartsheet.Meta(),
		Source: &smartsheet.Source{},
	})
}
