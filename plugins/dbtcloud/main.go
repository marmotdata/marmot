package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/dbtcloud/dbtcloud"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   dbtcloud.Meta(),
		Source: &dbtcloud.Source{},
	})
}
