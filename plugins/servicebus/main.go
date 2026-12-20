package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/servicebus/servicebus"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   servicebus.Meta(),
		Source: &servicebus.Source{},
	})
}
