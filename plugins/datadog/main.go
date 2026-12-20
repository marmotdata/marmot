package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/datadog/datadog"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   datadog.Meta(),
		Source: &datadog.Source{},
	})
}
