package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/linear/linear"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   linear.Meta(),
		Source: &linear.Source{},
	})
}
