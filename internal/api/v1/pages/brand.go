package pages

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/brandread"
	"github.com/marmotdata/marmot/internal/core/datapage"
)

// brand is how the instance's pages look, or nil when nobody chose or when it cannot be read: a page without its colours still says what it says.
func (h *Handler) brand(ctx context.Context) *datapage.Brand {
	b, err := h.service.Brand(ctx)
	if err != nil {
		log.Error().Err(err).Msg("A page is shown without its brand")
		return nil
	}
	if *b == (datapage.Brand{}) {
		return nil
	}
	return b
}

// BrandSet is how pages look, with where a look can be read from.
type BrandSet struct {
	datapage.Brand
	// Website is the domain that Marmot's own address or the person's email address says is the company's, absent when neither does. Nothing was asked of it.
	Website string `json:"website,omitempty"`
} // @name DataPageBrandSet

// @Summary Get how pages look
// @Description The logo, main colour and font every page has, none of them when nobody chose any, and the company's likely website.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Success 200 {object} BrandSet
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID getPageBrand
// @Router /api/v1/page-brand [get]
func (h *Handler) getBrand(w http.ResponseWriter, r *http.Request) {
	b, err := h.service.Brand(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, BrandSet{Brand: *b, Website: website(h.config.Server.RootURL, person(r).AsUser())})
}

// @Summary Set how pages look
// @Description Sets the logo, main colour and font of every page at once, also of those opened by a link. Whatever is left out goes back to Marmot's own. A logo is a PNG, JPEG, WebP or GIF as a base64 data address, and is drawn anew at the size of a logo.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body datapage.Brand true "How pages look"
// @Success 200 {object} BrandSet
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID setPageBrand
// @Router /api/v1/page-brand [put]
func (h *Handler) setBrand(w http.ResponseWriter, r *http.Request) {
	var in datapage.Brand
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if err := h.service.SetBrand(r.Context(), in, person(r).ID()); err != nil {
		fail(w, r, err)
		return
	}
	h.getBrand(w, r)
}

// BrandReadRequest names a web page to read a brand from.
type BrandReadRequest struct {
	// Address is a public web page, with or without its https.
	Address string `json:"address"`
} // @name DataPageBrandReadRequest

// BrandFound is what a web page looks like. Nothing of it is kept until someone sets it.
type BrandFound struct {
	// Host is where it was read.
	Host string `json:"host"`
	// Logos are the page's logos drawn anew, the likeliest first.
	Logos []datapage.Logo `json:"logos"`
	// SVGLogo is whether it has a logo that is an SVG.
	SVGLogo bool `json:"svg_logo,omitempty"`
	// SVG is that logo when it is nothing but shapes, written anew. It is only for drawing in an image element, where nothing in it runs or is fetched, and never for the markup of a page. Marmot keeps none.
	SVG string `json:"svg,omitempty"`
	// Colors are its colours, the likeliest main one first.
	Colors []string `json:"colors"`
	// FontName is the name of its font and Font the one of ours that comes nearest.
	FontName string `json:"font_name,omitempty"`
	Font     string `json:"font,omitempty" enums:"sans,serif"`
} // @name DataPageBrandFound

// @Summary Read a brand from a web page
// @Description Reads the logo, colours and font of a public web page as a suggestion, and changes nothing. Marmot connects to public addresses only, on ports 80 and 443, and runs none of the page's scripts. An address that is not public is answered like one that cannot be reached.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body BrandReadRequest true "The page to read"
// @Success 200 {object} BrandFound
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 502 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID readPageBrand
// @Router /api/v1/page-brand/read [post]
func (h *Handler) readBrand(w http.ResponseWriter, r *http.Request) {
	var in BrandReadRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	select {
	case h.reading <- struct{}{}:
		defer func() { <-h.reading }()
	default:
		fail(w, r, datapage.ErrCrowded)
		return
	}
	// What was read is drawn within the same time
	ctx, cancel := context.WithTimeout(r.Context(), brandread.MaxTime)
	defer cancel()
	found, err := h.brands.Read(ctx, in.Address)
	switch {
	case errors.Is(err, brandread.ErrAddress):
		respond(w, http.StatusBadRequest, "not_an_address", "This is not the address of a web page", "")
		return
	case err != nil:
		log.Info().Err(err).Str("user", person(r).ID()).Msg("A web page could not be read for its brand")
		respond(w, http.StatusBadGateway, "page_not_read", "The page could not be read. It has to be one that anyone on the internet can open", "")
		return
	}
	out := BrandFound{Host: found.Host, SVGLogo: found.SVGLogo, SVG: found.SVG, Logos: []datapage.Logo{}, FontName: found.Font, Font: found.Kind}
	for _, file := range found.Logos {
		if l, err := datapage.NewLogo(ctx, file); err == nil && !slices.Contains(out.Logos, *l) {
			out.Logos = append(out.Logos, *l)
		}
	}
	if found.SVG != "" {
		found.Prefer(found.SVGColor)
	} else if len(out.Logos) > 0 {
		found.Prefer(out.Logos[0].Color)
	}
	out.Colors = append([]string{}, found.Colors...)
	common.RespondJSON(w, http.StatusOK, out)
}
