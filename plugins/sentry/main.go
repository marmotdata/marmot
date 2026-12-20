package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/sentry/sentry"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   sentry.Meta(),
		Source: &sentry.Source{},
	})
}
