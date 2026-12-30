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
	assert.ErrorContains(t, hidden, "the connection may lack a permission")
	assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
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
				_, err := f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(toolReadPage, map[string]any{"site_id": testSite, "page_id": id}))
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
				_, err := f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(toolListMessages, map[string]any{"team_id": testTeam, "channel_id": id}))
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
	_, err := f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(toolListMessages, map[string]any{"team_id": testTeam, "channel_id": testChannel}))
	assert.Error(t, err)
}

const (
	otherSite    = "contoso.sharepoint.com,7a1b2c3d-0000-4000-8000-0000000000f1,7a1b2c3d-0000-4000-8000-0000000000f2"
	otherDrive   = "b!AcquisitionPrivateChannel01"
	otherTeam    = "5e1f0000-0000-4000-8000-0000000000ff"
	otherChannel = "19:boardroom0001@thread.tacv2"
	missingFile  = "01MISSING001"
)

// readRoutes answers for a file, a page and a channel in a drive, site and team.
func (f *fake) readRoutes(site, drive, team, channel string) {
	f.on("GET /drives/"+drive+"/items/01FILE000009", 200, `{"id":"01FILE000009","name":"offer.txt","file":{"mimeType":"text/plain"}}`)
	f.on("GET /drives/"+drive+"/items/01FILE000009/content", 200, "raw:We buy Initech")
	f.on("GET /sites/"+site+"/pages/"+testPage+"/microsoft.graph.sitePage?$expand=canvasLayout", 200, `{"id":"`+testPage+`","title":"Pay bands","webUrl":"https://contoso.sharepoint.com/sites/Finance/SitePages/Pay-bands.aspx","publishingState":{"level":"published"}}`)
	f.on("GET /teams/"+team+"/channels/"+channel, 200, `{"id":"`+channel+`","displayName":"General","membershipType":"standard"}`)
	f.on("GET /teams/"+team+"/channels/"+channel+"/messages?$top=20", 200, `{"value":[{"id":"1","messageType":"message","body":{"contentType":"text","content":"Layoffs in May"}}]}`)
}

func TestReadsReachWhatThePipelineAndItsToolsNameAndNoMore(t *testing.T) {
	missingPage := strings.Replace(testPage, "2222", "3333", 1)
	missingChannel := "19:ffeeddccbbaa@thread.tacv2"
	read := func(f *fake, config pluginsdk.RawConfig, tool string, params map[string]any) error {
		_, err := f.source().ExecuteTool(t.Context(), config, toolReq(tool, params))
		return err
	}
	t.Run("outside", func(t *testing.T) {
		for name, config := range map[string]pluginsdk.RawConfig{
			"a site by URL and a team": tenantConfig(nil), "by ID": namedConfig(), "nothing": secretConfig(nil),
			"another drive in capitals": secretConfig(map[string]any{"drives": []any{strings.ToUpper(otherDrive)}}),
		} {
			t.Run(name, func(t *testing.T) {
				f := newFake(t)
				f.tenant()
				f.readRoutes(otherSite, otherDrive, otherTeam, otherChannel)
				file := func(id string) error {
					return read(f, config, toolReadFile, map[string]any{"drive_id": otherDrive, "item_id": id})
				}
				page := func(id string) error {
					return read(f, config, toolReadPage, map[string]any{"site_id": otherSite, "page_id": id})
				}
				messages := func(id string) error {
					return read(f, config, toolListMessages, map[string]any{"team_id": otherTeam, "channel_id": id})
				}
				sameRefusal(t, file("01FILE000009"), file(missingFile), "01FILE000009", missingFile)
				sameRefusal(t, page(testPage), page(missingPage), testPage, missingPage)
				sameRefusal(t, messages(otherChannel), messages(missingChannel), otherChannel, missingChannel)
				assert.False(t, f.saw("GET /drives/"+otherDrive+"/items/01FILE000009"), "it is not even looked at")
			})
		}
	})
	t.Run("inside", func(t *testing.T) {
		for name, config := range map[string]pluginsdk.RawConfig{
			"a site by URL":  secretConfig(map[string]any{"sites": []any{"https://contoso.sharepoint.com/sites/Finance"}, "teams": []any{testTeam}, "include_team_sites": false}),
			"a site by ID":   secretConfig(map[string]any{"sites": []any{testSite}, "teams": []any{testTeam}, "include_team_sites": false}),
			"what tools may": secretConfig(map[string]any{"sites": []any{testSite}, "tools": map[string]any{"teams": []any{testTeam}, "libraries": []any{testDrive}}}),
		} {
			t.Run(name, func(t *testing.T) {
				f := newFake(t)
				f.tenant()
				f.readRoutes(testSite, testDrive, testTeam, testChannel)
				assert.NoError(t, read(f, config, toolReadFile, map[string]any{"drive_id": testDrive, "item_id": "01FILE000009"}))
				assert.NoError(t, read(f, config, toolReadPage, map[string]any{"site_id": testSite, "page_id": testPage}))
				assert.NoError(t, read(f, config, toolListMessages, map[string]any{"team_id": testTeam, "channel_id": testChannel}))
			})
		}
	})
	t.Run("a team's site", func(t *testing.T) {
		for include, want := range map[bool]codes.Code{true: codes.OK, false: codes.NotFound} {
			f := newFake(t)
			f.tenant()
			f.readRoutes(testTeamSit, testTDrive, testTeam, testChannel)
			config := secretConfig(map[string]any{"teams": []any{testTeam}, "include_team_sites": include})
			assert.Equal(t, want, code(read(f, config, toolReadFile, map[string]any{"drive_id": testTDrive, "item_id": "01FILE000009"})))
			assert.Equal(t, want, code(read(f, config, toolReadPage, map[string]any{"site_id": testTeamSit, "page_id": testPage})))
		}
	})
	t.Run("a named site that cannot be read", func(t *testing.T) {
		f := newFake(t)
		f.tenant()
		f.readRoutes(otherSite, otherDrive, otherTeam, otherChannel)
		f.on("GET /sites/contoso.sharepoint.com:/sites/Finance", 500, `{"error":{"code":"generalException","message":"no"}}`)
		err := read(f, tenantConfig(nil), toolReadFile, map[string]any{"drive_id": otherDrive, "item_id": "01FILE000009"})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "offer.txt")

		gone := "https://contoso.sharepoint.com/sites/Gone"
		config := secretConfig(map[string]any{"sites": []any{gone, "https://contoso.sharepoint.com/sites/Finance"}, "teams": []any{testTeam}})
		for _, status := range []int{403, 404, 500} {
			f := newFake(t)
			f.tenant()
			f.readRoutes(testSite, testDrive, testTeam, testChannel)
			f.on("GET /sites/contoso.sharepoint.com:/sites/Gone", status, `{"error":{"code":"itemNotFound","message":"no"}}`)
			assert.NoError(t, read(f, config, toolReadFile, map[string]any{"drive_id": testDrive, "item_id": "01FILE000009"}), "the other sites are still read")
			assert.NoError(t, read(f, config, toolReadPage, map[string]any{"site_id": testSite, "page_id": testPage}))
			err := read(f, config, toolReadPage, map[string]any{"site_id": otherSite, "page_id": testPage})
			assert.Equal(t, status != 500, code(err) == codes.NotFound, "a failure that may pass is not told as absent")
		}
	})
}

func TestReadFileDoesNotReadAPage(t *testing.T) {
	for _, name := range []string{"Plans-for-spring.aspx", "PLANS.ASPX"} {
		f := newFake(t)
		item := "GET /drives/" + testDrive + "/items/01PAGE000001"
		f.on(item, 200, `{"id":"01PAGE000001","name":"`+name+`","file":{"mimeType":"text/html"}}`)
		f.on(item+"/content", 200, "raw:<%@ Page %> We close the Leeds office")
		_, err := f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(toolReadFile, map[string]any{"drive_id": testDrive, "item_id": "01PAGE000001"}))
		assert.Equal(t, codes.InvalidArgument, code(err))
		assert.False(t, f.saw(item+"/content"))
	}
}

func TestReadsAnswerForWhatGraphRefusesAsForNone(t *testing.T) {
	f := newFake(t)
	refused := `{"error":{"code":"Forbidden","message":"no"}}`
	missingPage := strings.Replace(testPage, "2222", "3333", 1)
	f.on("GET /drives/"+testDrive+"/items/01FILE000009", 403, refused)
	f.on("GET /sites/"+testSite+"/pages/"+testPage+"/microsoft.graph.sitePage?$expand=canvasLayout", 403, refused)
	f.on("GET /teams/"+testTeam+"/channels/"+testChannel, 403, refused)
	read := func(tool string, params map[string]any) error {
		_, err := f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(tool, params))
		return err
	}
	file := func(id string) error {
		return read(toolReadFile, map[string]any{"drive_id": testDrive, "item_id": id})
	}
	page := func(id string) error {
		return read(toolReadPage, map[string]any{"site_id": testSite, "page_id": id})
	}
	channel := func(id string) error {
		return read(toolListMessages, map[string]any{"team_id": testTeam, "channel_id": id})
	}
	sameRefusal(t, file("01FILE000009"), file(missingFile), "01FILE000009", missingFile)
	sameRefusal(t, page(testPage), page(missingPage), testPage, missingPage)
	sameRefusal(t, channel(testChannel), channel("19:ffeeddccbbaa@thread.tacv2"), testChannel, "19:ffeeddccbbaa@thread.tacv2")
}
