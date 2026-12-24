package brandread

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// home is a home page as one kind of site builder writes it, with what a person would call its look. Nothing here is of a real company.
type home struct {
	// files are by their path, the page itself at /.
	files map[string]string
	// logo is the file a person would take, empty when there is none to take.
	logo, color, kind string
}

// buttons is the part of Bootstrap that names its own colours.
const buttons = `:root{--bs-blue:#0d6efd;--bs-primary:#0d6efd;--bs-red:#dc3545;--bs-link-color:#0d6efd}.btn-primary{background-color:#0d6efd;border-color:#0d6efd}.btn-danger{background-color:#dc3545}.alert-success{background:#d1e7dd;color:#0f5132}.alert-danger{color:#842029;background-color:#f8d7da}.text-info{color:#0dcaf0}body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif}`

var homes = map[string]home{
	"a shop on a hosted theme": {files: map[string]string{
		"/": `<link rel="stylesheet" href="/base.css"><link rel="icon" href="/fav.png"><style data-shopify>:root{--font-body-family: "Assistant", sans-serif;--font-heading-family:"Assistant", sans-serif;--color-base-text: 18, 18, 18;--color-base-background-1: 255, 255, 255;--color-base-accent-1: 176, 58, 46;--color-base-accent-2: 51, 79, 180;--gradient-base-accent-1: #b03a2e}</style>
			<header><h1 class="header__heading"><a href="/" class="header__heading-link"><span class="h2">Oat Mill</span><div class="header__heading-logo-wrapper"><img src="/files/mark.png" class="header__heading-logo motion-reduce" alt="Oat Mill"></div></a></h1></header><img src="/files/hero.jpg">`,
		"/base.css": `.button{background-color:rgba(var(--color-button),1)}.errors{color:#eb001b}.badge{background:#334fb4}`, "/files/mark.png": "own", "/fav.png": "fav",
	}, logo: "own", color: "#b03a2e", kind: "sans"},
	"a blog with block styles": {files: map[string]string{
		"/": `<style id="global-styles-inline-css">:root{--wp--preset--color--black:#000000;--wp--preset--color--cyan-bluish-gray:#abb8c3;--wp--preset--color--pale-pink:#f78da7;--wp--preset--color--vivid-red:#cf2e2e;--wp--preset--color--luminous-vivid-orange:#ff6900;--wp--preset--color--luminous-vivid-amber:#fcb900;--wp--preset--color--light-green-cyan:#7bdcb5;--wp--preset--color--vivid-green-cyan:#00d084;--wp--preset--color--pale-cyan-blue:#8ed1fc;--wp--preset--color--vivid-cyan-blue:#0693e3;--wp--preset--color--vivid-purple:#9b51e0;--wp--preset--color--base:#f7f3ec;--wp--preset--color--contrast:#1f2a24}.has-vivid-red-color{color:var(--wp--preset--color--vivid-red)}</style>
			<link rel="stylesheet" href="/theme.css"><link rel="apple-touch-icon" href="/touch.png"><a href="/" class="custom-logo-link"><img src="/up/heron.png" class="custom-logo" alt="Heron Trust"></a>`,
		"/theme.css": `body{font-family:Lora, Georgia, serif;color:#1f2a24}a{color:#2f6b4f}.wp-block-button__link{background-color:#2f6b4f;color:#fff}.site-footer{background:#2f6b4f}`, "/up/heron.png": "own", "/touch.png": "touch",
	}, logo: "own", color: "#2f6b4f", kind: "serif"},
	"a page builder with global colours": {files: map[string]string{
		"/":             `<link rel="stylesheet" href="/frontend.css"><link rel="stylesheet" href="/post-7.css"><div class="elementor-widget-theme-site-logo"><div class="elementor-widget-container"><a href="/"><img width="300" src="/up/nordlift.webp" alt=""></a></div></div>`,
		"/frontend.css": `.elementor-button{background-color:#69727d}.elementor-message-success{color:#5cb85c}.elementor-message-danger{color:#d9534f}`,
		"/post-7.css":   `.elementor-kit-7{--e-global-color-primary:#f4511e;--e-global-color-secondary:#54595F;--e-global-color-text:#7A7A7A;--e-global-color-accent:#f4511e;--e-global-typography-primary-font-family:"Roboto";--e-global-typography-text-font-family:"Roboto"}.elementor-kit-7 h1{font-family:"Roboto", Sans-serif}`, "/up/nordlift.webp": "own",
	}, logo: "own", color: "#f4511e", kind: "sans"},
	"a visual builder that calls nothing a logo": {files: map[string]string{
		"/": `<link href="/site.webflow.css" rel="stylesheet"><link href="/fav.png" rel="shortcut icon" type="image/x-icon"><link href="/webclip.png" rel="apple-touch-icon">
			<div class="navbar w-nav"><a href="/" class="navbar_brand w-nav-brand"><img src="/a/63f1_fernway.png" loading="lazy" alt=""></a></div><div class="customers"><img src="/a/63f2_logo-harbour.png" alt="Harbour logo"></div>`,
		"/site.webflow.css":   `.w-button{background-color:#3898ec;color:#fff}.w-form-fail{background-color:#ffdede}.w-form-done{background-color:#ddd}body{color:#1a1a2e;font-family:Satoshi, sans-serif}.button{background-color:#5b2be0}.button.is-secondary{color:#5b2be0;border:1px solid #5b2be0}.section_cta{background-color:#5b2be0}`,
		"/a/63f1_fernway.png": "own", "/a/63f2_logo-harbour.png": "customer", "/webclip.png": "touch", "/fav.png": "fav",
	}, logo: "own", color: "#5b2be0", kind: "sans"},
	"an app site of utility classes": {files: map[string]string{
		"/":               `<link rel="stylesheet" href="/app.css"><link rel="apple-touch-icon" href="/apple-icon.png"><header><a href="/"><span class="sr-only">Quillbase</span><svg viewBox="0 0 100 24" class="h-8 w-auto"><path d="M0 0"/></svg></a></header><section><img alt="Tuple logo" src="/customers/tuple.png"></section>`,
		"/app.css":        `body{font-family:var(--font-inter)}.font-sans{font-family:Inter, ui-sans-serif, system-ui, sans-serif}.bg-teal-600{--tw-bg-opacity:1;background-color:rgb(13 148 136 / var(--tw-bg-opacity, 1))}.hover\:bg-teal-500:hover{--tw-bg-opacity:1;background-color:rgb(20 184 166 / var(--tw-bg-opacity, 1))}.text-teal-600{--tw-text-opacity:1;color:rgb(13 148 136 / var(--tw-text-opacity, 1))}.bg-gray-900{background-color:rgb(17 24 39 / var(--tw-bg-opacity, 1))}.text-red-600{color:rgb(220 38 38 / var(--tw-text-opacity, 1))}`,
		"/apple-icon.png": "touch", "/customers/tuple.png": "customer",
	}, logo: "touch", color: "#0d9488", kind: "sans"},
	"an app site with colours as variables": {files: map[string]string{
		"/":              `<link rel="stylesheet" href="/app.css"><link rel="icon" href="/icon.png"><img src="/logo-dark.png" alt="Peatline"><img src="/logo-light.png" alt="Peatline">`,
		"/app.css":       `:root,:host{--color-red-500:oklch(63.7% .237 25.331);--color-orange-600:oklch(64.6% .222 41.116);--color-blue-600:oklch(54.6% .245 262.881);--font-sans:"Figtree", sans-serif}:root{--background:0 0% 100%;--primary:21 90% 48%;--primary-foreground:60 9% 98%;--destructive:0 84% 60%;--ring:21 90% 48%}.bg-primary{background-color:hsl(var(--primary))}`,
		"/logo-dark.png": "own", "/logo-light.png": "own on dark", "/icon.png": "icon",
	}, logo: "own", color: "#e9590c", kind: "sans"},
	"an agency on a stock theme": {files: map[string]string{
		"/":                  `<link rel="stylesheet" href="/bootstrap.min.css"><link rel="stylesheet" href="/slick.css"><link rel="stylesheet" href="/fontawesome.css"><link rel="stylesheet" href="/style.css"><nav class="navbar"><a class="navbar-brand" href="/"><img src="/img/brightside.png" height="40"></a></nav>`,
		"/bootstrap.min.css": buttons, "/slick.css": `.slick-dots{color:#000}`, "/fontawesome.css": `@font-face{font-family:"Font Awesome 6 Free"}.fa{font-family:"Font Awesome 6 Free"}`,
		"/style.css": `body{font-family:"Poppins", sans-serif}.btn-primary{background-color:#c2185b;border-color:#c2185b}a{color:#c2185b}`, "/img/brightside.png": "own",
	}, logo: "own", color: "#c2185b", kind: "sans"},
	"a portfolio on a template": {files: map[string]string{
		"/":         `<link rel="stylesheet" href="/site.css"><div class="header-title-logo"><a href="/"><img elementtiming="nbf-header-logo-desktop" src="/s/juniper.png" alt="Juniper Studio"></a></div>`,
		"/site.css": `:root{--white-hsl:0,0%,100%;--black-hsl:20,12%,12%;--accent-hsl:158,46%,28%;--lightAccent-hsl:40,33%,93%;--darkAccent-hsl:20,12%,30%;--heading-font-font-family:"freight-display-pro"}h1{font-family:freight-display-pro, serif}p{font-family:freight-text-pro, serif}`, "/s/juniper.png": "own",
	}, logo: "own", color: "#276851", kind: "serif"},
	"an old page of tables": {files: map[string]string{
		"/": `<html><head><title>Dunmore Pumps</title></head><body bgcolor="#ffffff" link="#003399"><table><tr><td bgcolor="#003399"><img src="images/header_logo.gif"></td></tr><tr><td><font face="Verdana" color="#003399">Pumps since 1962</font></td></tr></table>`, "/images/header_logo.gif": "own",
	}, logo: "own", color: "#003399", kind: ""},
	"a bank": {files: map[string]string{
		"/":              `<meta name="theme-color" content="#ffffff"><link rel="stylesheet" href="/clientlib.css"><link rel="apple-touch-icon" href="/touch.png"><div class="cmp-header"><a class="cmp-header__logo"><img src="/dam/bank.png" alt="Marlow Bank home"></a></div>`,
		"/clientlib.css": `body{font-family:"MarlowText", Arial, sans-serif}.cmp-button--primary{background-color:#a6192e}.cmp-button--primary:hover{background-color:#7d1323}.cmp-link{color:#a6192e}.cmp-notification--info{background-color:#e5f2fb;border-color:#0072ce}.cmp-notification--ok{border-color:#2e8540}.cmp-chart .s1{fill:#0072ce}.cmp-chart .s2{fill:#0072ce}`, "/dam/bank.png": "own", "/touch.png": "touch",
	}, logo: "own", color: "#a6192e", kind: "sans"},
	"a newspaper": {files: map[string]string{
		"/":         `<meta name="theme-color" content="#fff"><link rel="stylesheet" href="/news.css"><link rel="apple-touch-icon" sizes="180x180" href="/touch-180.png"><h1><a href="/" aria-label="The Fenland Post logo"><svg><path/></svg></a></h1>`,
		"/news.css": `body{font-family:"Tiempos Text", Georgia, serif;color:#111}h2{font-family:"Tiempos Headline", Georgia, serif}.kicker{color:#0b6e4f}.live{background:#d0021b}.subscribe{background:#0b6e4f}.nav a:hover{color:#0b6e4f}`, "/touch-180.png": "touch",
	}, logo: "touch", color: "#0b6e4f", kind: "serif"},
	"a page a script builds": {files: map[string]string{
		"/": `<meta name="theme-color" content="#ff5a36"><link rel="icon" href="/icon-32.png"><link rel="stylesheet" href="/index.css"><div id="root"></div><script src="/index.js"></script>`, "/index.css": `body{margin:0}`, "/icon-32.png": "fav",
	}, logo: "fav", color: "#ff5a36", kind: ""},
	"a site under a cookie notice": {files: map[string]string{
		"/":         `<style id="onetrust-style">#onetrust-banner-sdk{background-color:#fff}#onetrust-accept-btn-handler{background-color:#68b631;border-color:#68b631;color:#fff}#onetrust-pc-btn-handler{color:#68b631;border:1px solid #68b631}#onetrust-consent-sdk a{color:#68b631}.ot-switch{background-color:#68b631}</style><link rel="stylesheet" href="/main.css"><div class="Logo_root__x1"><img src="/static/kestrel.png" alt="Kestrel"></div>`,
		"/main.css": `body{font-family:"Manrope", sans-serif}.Button_primary__a{background:#1746a2}.Link__b{color:#1746a2}`, "/static/kestrel.png": "own",
	}, logo: "own", color: "#1746a2", kind: "sans"},
	"a site with a dark side": {files: map[string]string{
		"/":         `<link rel="stylesheet" href="/main.css"><a href="/"><img src="/wren.png" alt="Wren"></a>`,
		"/main.css": `:root{--accent:#a3400f}[data-theme=dark]{--accent:#f2a37c}@media (prefers-color-scheme:dark){:root:not([data-theme=light]){--accent:#f2a37c;--accent-soft:#f2a37c}.x{color:#f2a37c}}a{color:var(--accent)}body{font-family:"Wren Sans", sans-serif}`, "/wren.png": "own",
	}, logo: "own", color: "#a3400f", kind: "sans"},
	"a house in black and white": {files: map[string]string{
		"/":         `<link rel="stylesheet" href="/main.css"><a class="logo" href="/"><img src="/marque.png" alt="Maison"></a>`,
		"/main.css": `body{font-family:"Futura PT", sans-serif;color:#000}.btn{background:#111;color:#fff}.error{color:#d32f2f}.form__error{border-color:#d32f2f}.field--invalid{border-color:#d32f2f}`, "/marque.png": "own",
	}, logo: "own", color: "", kind: "sans"},
	"a school with a crest": {files: map[string]string{
		"/":           `<link rel="stylesheet" href="/vendor.css"><link rel="stylesheet" href="/school.css"><div id="branding"><a href="/"><img src="/crest.png" alt="Aldersgate College home"></a></div><img src="/partners/logo-council.png" alt="Council logo">`,
		"/vendor.css": buttons, "/school.css": `body{font-family:"Source Sans Pro", sans-serif}h1,h2{font-family:"Merriweather", serif}#masthead{background-color:#4b1d5e}#footer{background-color:#4b1d5e}a{color:#4b1d5e}.cta{background:#f2b705}`, "/crest.png": "own", "/partners/logo-council.png": "customer",
	}, logo: "own", color: "#4b1d5e", kind: "sans"},
}

func TestHomePagesOfManyKinds(t *testing.T) {
	for name, h := range homes {
		t.Run(name, func(t *testing.T) {
			s, _ := serve(t, h.files)
			got, err := open().Read(t.Context(), s.URL)
			require.NoError(t, err)
			logo, color := "", ""
			if len(got.Logos) > 0 {
				logo = string(got.Logos[0])
			}
			if len(got.Colors) > 0 {
				color = got.Colors[0]
			}
			assert.Equal(t, h.logo, logo, "logo")
			if h.color == "" || color == "" {
				assert.Equal(t, h.color, color, "colour")
			} else {
				assert.True(t, near(h.color, color), "colour: want %s, got %s", h.color, color)
			}
			assert.Equal(t, h.kind, got.Kind, "font %s", got.Font)
		})
	}
}
