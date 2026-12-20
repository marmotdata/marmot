package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/rabbitmq/rabbitmq"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   rabbitmq.Meta(),
		Source: &rabbitmq.Source{},
	})
}
