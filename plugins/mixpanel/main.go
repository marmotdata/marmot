package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/mixpanel/mixpanel"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   mixpanel.Meta(),
		Source: &mixpanel.Source{},
	})
}
