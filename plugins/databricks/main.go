package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/databricks/databricks"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   databricks.Meta(),
		Source: &databricks.Source{},
	})
}
