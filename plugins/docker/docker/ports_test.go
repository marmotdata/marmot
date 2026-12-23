package docker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Docker answers with the port it picked while a container lives, paused or not, and only with what was asked for once it stopped.
func TestPortsByState(t *testing.T) {
	c := &containerInfo{}
	c.HostConfig.PortBindings = map[string][]portBinding{"84/tcp": {{HostPort: ""}}}
	c.NetworkSettings.Ports = map[string][]portBinding{"84/tcp": {{HostIP: "0.0.0.0", HostPort: "32771"}}}
	for state, want := range map[string]string{"running": "32771:84/tcp", "paused": "32771:84/tcp", "exited": "random:84/tcp"} {
		c.State.Status = state
		assert.Equal(t, []string{want}, c.ports(), state)
	}
}
