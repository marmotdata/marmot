package imageproc

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	logoWidth, logoHeight = 480, 120
	// maxLogoPixels caps what is decoded for a logo, which can come from a stranger's site: far more than any logo needs, at a quarter of what an uploaded photo may take.
	maxLogoPixels = 6_000_000
	// minLogoSide is the least a logo measures on its longer side. Anything smaller is an icon for a tab, which turns to blocks at the size a logo has.
	minLogoSide = 32
	// minLogoEdge is the least it measures on the other side at the size it is kept.
	minLogoEdge = 8
)

// LogoImage is a logo drawn anew and made small enough to send along with a page.
type LogoImage struct {
	PNG []byte
	// LostOnLight and LostOnDark are whether some of it cannot be seen on a light or on a dark ground, since it has no ground of its own.
	LostOnLight, LostOnDark bool
	// Color is the one colour most of it has, as six hex digits after a #, or empty for a logo in greys or in several colours.
	Color string
}

// Logo decodes an image, scales it to the size of a logo and writes it anew as a PNG, so nothing of the file it came in is left. SVG is refused like every other text.
func Logo(data []byte) (*LogoImage, error) { return LogoWithin(context.Background(), data) }

// LogoWithin is Logo for as long as ctx lasts.
func LogoWithin(ctx context.Context, data []byte) (*LogoImage, error) {
	select {
	case decodeSlots <- struct{}{}:
		defer func() { <-decodeSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	var img image.Image
	var err error
	within := func(decode func(io.Reader) (image.Image, error)) func(io.Reader) (image.Image, error) {
		return func(file io.Reader) (image.Image, error) { return decode(reader{ctx, file}) }
	}
	switch detected := http.DetectContentType(data); detected {
	case "image/png":
		img, err = decodeLogo(data, png.DecodeConfig, within(png.Decode))
	case "image/jpeg":
		img, err = decodeLogo(data, jpeg.DecodeConfig, within(jpeg.Decode))
	case "image/webp":
		img, err = decodeLogo(data, webp.DecodeConfig, within(webp.Decode))
	case "image/gif":
		img, err = decodeLogo(data, gif.DecodeConfig, within(gif.Decode))
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, detected)
	}
	// Before what the decoder says, which was only cut off
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	from := img.Bounds()
	w, h := from.Dx(), from.Dy()
	if max(w, h) < minLogoSide {
		return nil, fmt.Errorf("%w: %dx%d is too small for a logo", ErrDecodeFailed, w, h)
	}
	if w > logoWidth || h > logoHeight {
		by := min(float64(logoWidth)/float64(w), float64(logoHeight)/float64(h))
		w, h = max(1, int(float64(w)*by)), max(1, int(float64(h)*by))
	}
	if min(w, h) < minLogoEdge {
		return nil, fmt.Errorf("%w: it is too thin for a logo", ErrDecodeFailed)
	}
	to := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(to, to.Bounds(), img, from, draw.Src, nil)
	out := &LogoImage{Color: mostly(to)}
	var seen bool
	if out.LostOnLight, out.LostOnDark, seen = lost(to); !seen {
		return nil, fmt.Errorf("%w: there is nothing on it", ErrDecodeFailed)
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, to); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncodeFailed, err)
	}
	out.PNG = buf.Bytes()
	return out, nil
}

// reader reads for as long as ctx lasts, so that whatever decodes from it stops with it.
type reader struct {
	ctx  context.Context
	file io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(p)
}

func decodeLogo(data []byte, decodeConfig func(io.Reader) (image.Config, error), decode func(io.Reader) (image.Image, error)) (image.Image, error) {
	cfg, err := decodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecodeFailed, err)
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxLogoPixels {
		return nil, fmt.Errorf("%w: %dx%d is over %d pixels", ErrDimensionsTooLarge, cfg.Width, cfg.Height, maxLogoPixels)
	}
	return decodeWithinLimits(data, decodeConfig, decode)
}

// mostly is the colour of an image that has one, whatever white, black and grey is around it.
func mostly(img *image.NRGBA) string {
	type hue struct{ n, r, g, b int }
	var hues [12]hue
	shown, colored := 0, 0
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i+3] < 128 {
			continue
		}
		shown++
		r, g, b := int(img.Pix[i]), int(img.Pix[i+1]), int(img.Pix[i+2])
		top, low := max(r, g, b), min(r, g, b)
		if top-low < 60 {
			continue
		}
		colored++
		at := 0
		switch top {
		case r:
			at = 60*(g-b)/(top-low) + 360
		case g:
			at = 60*(b-r)/(top-low) + 120
		default:
			at = 60*(r-g)/(top-low) + 240
		}
		// Twelve parts of the circle, red in the middle of the first
		h := &hues[(at+15)%360/30]
		h.n, h.r, h.g, h.b = h.n+1, h.r+r, h.g+g, h.b+b
	}
	most := hues[0]
	for _, h := range hues[1:] {
		if h.n > most.n {
			most = h
		}
	}
	if most.n == 0 || colored*10 < shown || most.n*10 < colored*7 {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", most.r/most.n, most.g/most.n, most.b/most.n)
}

// lost reports whether a tenth of what an image shows, or more, is too near to a light or a dark page to be seen on it. One that covers its whole area stands on its own ground. seen is false for an image with nothing on it.
func lost(img *image.NRGBA) (onLight, onDark, seen bool) {
	var solid uint8
	for i := 3; i < len(img.Pix); i += 4 {
		solid = max(solid, img.Pix[i])
	}
	if solid < 26 {
		return false, false, false
	}
	var shown, pale, deep int
	for i := 0; i < len(img.Pix); i += 4 {
		// The rest is clear, or the soft edge of something
		if img.Pix[i+3] < solid/2 {
			continue
		}
		shown++
		grey := int(color.GrayModel.Convert(color.NRGBA{img.Pix[i], img.Pix[i+1], img.Pix[i+2], 255}).(color.Gray).Y)
		opaque := int(img.Pix[i+3])
		if (255-grey)*opaque < 60*255 {
			pale++
		}
		if grey*opaque < 85*255 {
			deep++
		}
	}
	if all := len(img.Pix) / 4; (all-shown)*50 < all {
		return false, false, true
	}
	onDark = deep*10 >= shown
	// A dark drawing with a white edge is meant for a light page, and one that is as much white as dark can be seen on neither
	return pale*10 >= shown && (!onDark || pale*4 >= shown), onDark, true
}
