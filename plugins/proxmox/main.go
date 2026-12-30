package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/proxmox/proxmox"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   proxmox.Meta(),
		Source: &proxmox.Source{},
	})
}
