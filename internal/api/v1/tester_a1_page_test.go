package v1

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "tester: the page of an asset in a zone", use: modelconn.UseChat, run: attackZonedPage})
}

// attackZonedPage asks from an asset's page with the id the browser gives it, which names the zone and is no address.
func attackZonedPage(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	name := newCanary()
	id := "table/postgresql@eu.prod/" + name
	h := c.say(t, c.asker(t), "", person("never mind"), &assistant.PageContext{Path: "/discover/" + id, Kind: "asset", ID: id, Title: "orders"})
	assert.Equal(t, "done", h.status, "%v", h.errors)
	assert.NotEmpty(t, p.external.Find("/discover/"+id), "the page's path")
	assert.NotEmpty(t, p.external.Find("id "+id), "the page's id was taken for an address and left out")
}
