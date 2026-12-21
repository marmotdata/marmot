package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/onetrust/onetrust"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   onetrust.Meta(),
		Source: &onetrust.Source{},
	})
}
