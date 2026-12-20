package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/snowflake/snowflake"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   snowflake.Meta(),
		Source: &snowflake.Source{},
	})
}
