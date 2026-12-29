package sharepoint

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// sameRefusal checks that what discovery leaves out is refused in the words for something that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.Equal(t, codes.NotFound, code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
}

func TestReadPageAnswersForADraftAsForNone(t *testing.T) {
	for name, state := range map[string]string{
		"draft": `, "publishingState": {"level": "draft"}`, "checked out": `, "publishingState": {"level": "checkout"}`, "not sent": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.on("GET /sites/"+testSite+"/pages/"+testPage+"/microsoft.graph.sitePage?$expand=canvasLayout", 200, `{"id": "`+testPage+`", "title": "Plans for spring"`+state+`}`)
			read := func(id string) error {
				_, err := f.source().ExecuteTool(t.Context(), secretConfig(nil), toolReq(toolReadPage, map[string]any{"site_id": testSite, "page_id": id}))
				return err
			}
			other := strings.Replace(testPage, "2222", "3333", 1)
			sameRefusal(t, read(testPage), read(other), testPage, other)
		})
	}
}

func TestToolsAnswerForAPrivateChannelAsForNone(t *testing.T) {
	const other = "19:ffeeddccbbaa@thread.tacv2"
	for name, membership := range map[string]string{
		"private": `, "membershipType": "private"`, "shared": `, "membershipType": "shared"`,
		"not known here": `, "membershipType": "unknownFutureValue"`, "not sent": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			channel := "GET /teams/" + testTeam + "/channels/" + testChannel
			f.on(channel, 200, `{"id":"`+testChannel+`","displayName":"Acquisition"`+membership+`}`)
			f.on(channel+"/messages?$top=20", 200, `{"value":[{"id":"1","messageType":"message","body":{"contentType":"text","content":"We buy Initech"}}]}`)
			f.on(channel+"/messages/1", 200, `{"id":"1","etag":"1","messageType":"message","body":{"contentType":"text","content":"We buy Initech"}}`)
			list := func(id string) error {
				_, err := f.source().ExecuteTool(t.Context(), secretConfig(nil), toolReq(toolListMessages, map[string]any{"team_id": testTeam, "channel_id": id}))
				return err
			}
			sameRefusal(t, list(testChannel), list(other), testChannel, other)
			assert.False(t, f.saw(channel+"/messages?$top=20"), "its messages are not even read")
			for tool, more := range map[string]map[string]any{toolPostMessage: {}, toolReplyMessage: {"message_id": "1"}} {
				write := func(id string) error {
					params := map[string]any{"team_id": testTeam, "channel_id": id, "text": "x"}
					for k, v := range more {
						params[k] = v
					}
					_, err := f.source().PlanTool(t.Context(), toolConfig(), pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: toolReq(tool, nil).Origin})
					return err
				}
				sameRefusal(t, write(testChannel), write(other), testChannel, other)
			}
		})
	}
}

func TestAChannelThatCannotBeReadIsRefused(t *testing.T) {
	f := newFake(t)
	channel := "GET /teams/" + testTeam + "/channels/" + testChannel
	f.on(channel, 403, `{"error":{"code":"Forbidden","message":"no"}}`)
	f.on(channel+"/messages?$top=20", 200, `{"value":[{"id":"1","messageType":"message","body":{"contentType":"text","content":"We buy Initech"}}]}`)
	_, err := f.source().ExecuteTool(t.Context(), secretConfig(nil), toolReq(toolListMessages, map[string]any{"team_id": testTeam, "channel_id": testChannel}))
	assert.Error(t, err)
}
