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

func TestALogoIsDrawnAnewAtItsSize(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{{3000, 600, 480, 96}, {600, 3000, 24, 120}, {200, 50, 200, 50}, {5000, 32, 480, 3}, {6000, 1, 480, 1}} {
		l, err := Logo(createTestPNG(t, c.w, c.h))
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
	small := createTestPNG(t, 50, 50)
	for name, file := range map[string][]byte{
		"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`), "a page": []byte("<html>"), "nothing": nil,
		"a tab's icon": createTestPNG(t, 16, 16), "cut": small[:len(small)/2],
		"huge": withPNGSize(t, small, 9000, 9000), "wide": withPNGSize(t, small, 100_000, 10),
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
	}{{white, false, true, false}, {black, false, false, true}, {red, false, false, false}, {white, true, false, false}, {black, true, false, false}} {
		l := draw(c.c, c.ground)
		assert.Equal(t, [2]bool{c.light, c.dark}, [2]bool{l.LostOnLight, l.LostOnDark}, "%v on a ground %v", c.c, c.ground)
	}
}
