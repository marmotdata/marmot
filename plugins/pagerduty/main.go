package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/pagerduty/pagerduty"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   pagerduty.Meta(),
		Source: &pagerduty.Source{},
	})
}
