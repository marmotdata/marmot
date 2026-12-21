package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/productboard/productboard"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   productboard.Meta(),
		Source: &productboard.Source{},
	})
}
