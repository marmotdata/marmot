package datapage

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/imageproc"
	"github.com/marmotdata/marmot/internal/core/settings"
)

// Every page wears the instance's brand: a logo, one colour and a font. Whatever colour is chosen, the console works out from it the ones that can be read on a light and on a dark page (lib/pages/brand.ts), so nothing here has to be refused for its looks.

// brandSetting is the instance setting that holds a Brand.
const brandSetting = "pages.brand"

// maxLogo is the most bytes a logo has once it is drawn anew. It travels with every page.
const maxLogo = 256 << 10

// ErrBrand refuses a brand of which something is not what it should be.
var ErrBrand = errors.New("not a brand")

// ErrLogo refuses an image that cannot be a logo.
var ErrLogo = errors.New("not an image that can be a logo")

// Fonts are the fonts a page can have, the usual first.
var Fonts = []string{"sans", "serif", "mono"}

// Brand is how pages look. An empty one looks like Marmot.
type Brand struct {
	// Color is the main colour as six hex digits after a #.
	Color string `json:"color,omitempty"`
	Font  string `json:"font,omitempty" enums:"sans,serif,mono"`
	Logo  *Logo  `json:"logo,omitempty"`
} // @name DataPageBrand

// Logo is an image Marmot decoded and drew anew, whatever it was given.
type Logo struct {
	// Image is a PNG as a data address.
	Image string `json:"image"`
	// LostOnLight and LostOnDark are whether some of it cannot be seen on a light or a dark page, so it needs a ground of its own there.
	LostOnLight bool `json:"lost_on_light,omitempty"`
	LostOnDark  bool `json:"lost_on_dark,omitempty"`
	// Color is the one colour most of it has, when it has one, for telling what a company's colour is.
	Color string `json:"-"`
} // @name DataPageLogo

var hexColor = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// NewLogo makes a logo of an image file, for as long as ctx lasts.
func NewLogo(ctx context.Context, file []byte) (*Logo, error) {
	img, err := imageproc.LogoWithin(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLogo, err)
	}
	if len(img.PNG) > maxLogo {
		return nil, fmt.Errorf("%w: it takes %d bytes", ErrLogo, len(img.PNG))
	}
	return &Logo{Image: "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.PNG), LostOnLight: img.LostOnLight, LostOnDark: img.LostOnDark, Color: img.Color}, nil
}

// Brand is the instance's brand, empty when nobody set one.
func (s *Service) Brand(ctx context.Context) (*Brand, error) {
	var b Brand
	if _, err := settings.NewStore(s.store.db).Get(ctx, brandSetting, &b); err != nil {
		return nil, fmt.Errorf("reading the brand of pages: %w", err)
	}
	return &b, nil
}

// SetBrand changes how every page looks. Its logo is any image as a data address, which is always drawn anew, also one Marmot gave out itself.
func (s *Service) SetBrand(ctx context.Context, b Brand, by string) error {
	b.Color = strings.ToLower(b.Color)
	if b.Color != "" && !hexColor.MatchString(b.Color) {
		return fmt.Errorf("%w: a colour is six hex digits after a #", ErrBrand)
	}
	if b.Font != "" && !slices.Contains(Fonts, b.Font) {
		return fmt.Errorf("%w: there is no such font", ErrBrand)
	}
	if b.Logo != nil {
		kind, encoded, ok := strings.Cut(b.Logo.Image, ",")
		file, err := base64.StdEncoding.DecodeString(encoded)
		if !ok || !strings.HasPrefix(kind, "data:image/") || !strings.HasSuffix(kind, ";base64") || err != nil {
			return ErrLogo
		}
		if b.Logo, err = NewLogo(ctx, file); err != nil {
			return err
		}
	}
	if err := settings.NewStore(s.store.db).Set(ctx, brandSetting, b, by); err != nil {
		return fmt.Errorf("setting the brand of pages: %w", err)
	}
	log.Info().Str("user", by).Str("color", b.Color).Str("font", b.Font).Bool("logo", b.Logo != nil).Msg("The brand of pages was set")
	return nil
}
