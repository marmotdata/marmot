package pages

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/datapage"
)

func TestABrandIsOnEveryPageAndSetByAdministrators(t *testing.T) {
	f := newFixture(t, true)
	const at, read = "/api/v1/page-brand", "/api/v1/page-brand/read"
	page := f.made()
	assert.Nil(t, page.Brand, "a page nobody chose a brand for says nothing of one")
	for _, who := range []string{f.ana, f.key, f.app, ""} {
		for _, c := range [][3]string{{"GET", at, ""}, {"PUT", at, `{}`}, {"POST", read, `{"address":"example.com"}`}} {
			assert.Contains(t, []int{401, 403}, f.call(who, c[0], c[1], c[2]).Code)
		}
	}
	f.asAdmin("ana")
	for _, who := range []string{f.key, f.app} {
		assert.Equal(t, 403, f.call(who, "PUT", at, `{}`).Code, "only in person")
	}

	img := image.NewNRGBA(image.Rect(0, 0, 900, 300))
	for i := 0; i < len(img.Pix)/2; i += 4 {
		copy(img.Pix[i:], []byte{250, 250, 250, 255})
	}
	img.Set(3, 3, color.Black)
	var file bytes.Buffer
	require.NoError(t, png.Encode(&file, img))
	logo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(append(file.Bytes(), "tail"...))
	body, err := json.Marshal(datapage.Brand{Color: "#FFEE00", Font: "serif", Logo: &datapage.Logo{Image: logo}})
	require.NoError(t, err)
	var set, again datapage.Brand
	f.want(200, f.ana, "PUT", at, string(body), &set)
	assert.Equal(t, "#ffee00", set.Color)
	require.NotNil(t, set.Logo)
	assert.NotEqual(t, logo, set.Logo.Image, "the image is Marmot's own")
	assert.True(t, set.Logo.LostOnLight)
	f.want(200, f.ana, "GET", at, "", &again)
	assert.Equal(t, set, again)
	var p Page
	f.want(200, f.ana, "GET", "/"+page.ID, "", &p)
	require.NotNil(t, p.Brand)
	assert.Equal(t, set, *p.Brand)

	f.want(200, f.ana, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	var link MadeLink
	f.want(200, f.ana, "POST", "/"+page.ID+"/link", `{"days":7}`, &link)
	var out OutsidePage
	r := f.outside(link.Token)
	require.Equal(t, 200, r.Code, r.Body)
	require.NoError(t, json.Unmarshal(r.Body.Bytes(), &out))
	assert.Equal(t, &set, out.Brand)

	for body, code := range map[string]string{
		`{"color":"red"}`: "not_a_brand", `{"color":"#fff"}`: "not_a_brand", `{"color":"#ffffff;}"}`: "not_a_brand", `{"font":"Comic"}`: "not_a_brand",
		`{"logo":{"image":"https://example.com/a.png"}}`: "not_a_logo", `{"logo":{"image":"data:image/svg+xml;base64,PHN2Zz4="}}`: "not_a_logo", `{"logo":{"image":"data:image/png;base64,!!"}}`: "not_a_logo",
	} {
		var e ErrorResponse
		f.want(400, f.ana, "PUT", at, body, &e)
		assert.Equal(t, code, e.Code, body)
	}
	f.want(200, f.ana, "GET", at, "", &again)
	assert.Equal(t, set, again, "a refused change changes nothing")
	f.want(200, f.ana, "PUT", at, `{}`, nil)
	var plain Page
	f.want(200, f.ana, "GET", "/"+page.ID, "", &plain)
	assert.Nil(t, plain.Brand)

	for address, code := range map[string]string{"file:///etc/passwd": "not_an_address", "http://169.254.169.254/latest": "page_not_read", "http://localhost": "page_not_read"} {
		w := f.call(f.ana, "POST", read, `{"address":"`+address+`"}`)
		assert.Contains(t, w.Body.String(), `"`+code+`"`, address)
		assert.False(t, strings.Contains(w.Body.String(), "public address") || strings.Contains(w.Body.String(), "dial"), "nothing of the network is told")
	}
}
