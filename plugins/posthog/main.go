package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/posthog/posthog"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   posthog.Meta(),
		Source: &posthog.Source{},
	})
}
