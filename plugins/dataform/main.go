package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/dataform/dataform"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   dataform.Meta(),
		Source: &dataform.Source{},
	})
}
