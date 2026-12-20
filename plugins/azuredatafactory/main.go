package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/azuredatafactory/azuredatafactory"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   azuredatafactory.Meta(),
		Source: &azuredatafactory.Source{},
	})
}
