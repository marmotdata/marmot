package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/stepfunctions/stepfunctions"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   stepfunctions.Meta(),
		Source: &stepfunctions.Source{},
	})
}
