package imageproc

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func filledPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestALogoIsDrawnAnewAtItsSize(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{{3000, 600, 480, 96}, {600, 3000, 24, 120}, {200, 50, 200, 50}, {5000, 100, 480, 9}} {
		l, err := Logo(filledPNG(t, c.w, c.h))
		require.NoError(t, err)
		got, err := png.DecodeConfig(bytes.NewReader(l.PNG))
		require.NoError(t, err)
		assert.Equal(t, [2]int{c.wantW, c.wantH}, [2]int{got.Width, got.Height}, "%dx%d", c.w, c.h)
	}
	for name, file := range map[string][]byte{"jpeg": createTestJPEG(t, 100, 40), "gif": createTestGIF(t, 100, 40, 3)} {
		l, err := Logo(append(file, "<script>alert(1)</script>"...))
		require.NoError(t, err, name)
		assert.NotContains(t, string(l.PNG), "script")
	}
}

func TestWhatIsNoLogo(t *testing.T) {
	small := filledPNG(t, 50, 50)
	for name, file := range map[string][]byte{
		"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`), "a page": []byte("<html>"), "nothing": nil,
		"a tab's icon": filledPNG(t, 16, 16), "cut": small[:len(small)/2],
		"huge": withPNGSize(t, small, 9000, 9000), "thin": filledPNG(t, 5000, 32), "tall": filledPNG(t, 10, 6000), "wide": withPNGSize(t, small, 100_000, 10),
	} {
		_, err := Logo(file)
		assert.Error(t, err, name)
	}
}

func TestWhereALogoIsLost(t *testing.T) {
	draw := func(c color.Color, ground bool) *LogoImage {
		img := image.NewNRGBA(image.Rect(0, 0, 100, 40))
		for y := range 40 {
			for x := range 100 {
				if x > 20 && x < 80 {
					img.Set(x, y, c)
				} else if ground {
					img.Set(x, y, color.NRGBA{0, 90, 200, 255})
				}
			}
		}
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, img))
		l, err := Logo(buf.Bytes())
		require.NoError(t, err)
		return l
	}
	white, black, red := color.NRGBA{255, 255, 255, 255}, color.NRGBA{10, 10, 10, 255}, color.NRGBA{220, 40, 30, 255}
	for _, c := range []struct {
		c           color.Color
		ground      bool
		light, dark bool
	}{{white, false, true, false}, {black, false, false, true}, {red, false, false, false}, {color.NRGBA{80, 80, 80, 255}, false, false, true}, {color.NRGBA{208, 208, 208, 255}, false, true, false}, {color.NRGBA{0, 0, 0, 120}, false, false, true}, {white, true, false, false}, {black, true, false, false}} {
		l := draw(c.c, c.ground)
		assert.Equal(t, [2]bool{c.light, c.dark}, [2]bool{l.LostOnLight, l.LostOnDark}, "%v on a ground %v", c.c, c.ground)
	}
}

func TestALogoOfWhiteAndBlackNeedsAGroundEverywhere(t *testing.T) {
	half := image.NewNRGBA(image.Rect(0, 0, 100, 40))
	for y := range 40 {
		for x := 10; x < 90; x++ {
			half.Set(x, y, color.Gray{Y: uint8(255 * (x / 50))})
		}
	}
	light, dark, seen := lost(half)
	assert.Equal(t, [3]bool{true, true, true}, [3]bool{light, dark, seen})
	_, _, seen = lost(image.NewNRGBA(image.Rect(0, 0, 100, 40)))
	assert.False(t, seen)
}

func TestTheColourOfALogo(t *testing.T) {
	red, blue, black := color.NRGBA{200, 30, 40, 255}, color.NRGBA{20, 60, 200, 255}, color.NRGBA{10, 10, 10, 255}
	for name, c := range map[string]struct {
		paint []color.NRGBA
		want  string
	}{
		"one colour":             {[]color.NRGBA{red}, "#c81e28"},
		"one beside black":       {[]color.NRGBA{red, black, black}, "#c81e28"},
		"two as much":            {[]color.NRGBA{red, blue}, ""},
		"black alone":            {[]color.NRGBA{black}, ""},
		"hardly any of a colour": {[]color.NRGBA{red, black, black, black, black, black, black, black, black, black, black, black}, ""},
	} {
		img := image.NewNRGBA(image.Rect(0, 0, 120, 40))
		for x := range 120 {
			for y := range 40 {
				img.SetNRGBA(x, y, c.paint[x*len(c.paint)/120])
			}
		}
		assert.Equal(t, c.want, mostly(img), name)
	}
}
