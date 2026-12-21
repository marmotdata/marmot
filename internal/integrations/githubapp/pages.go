package githubapp

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"

	"github.com/rs/zerolog/log"
)

// pageCSS is the one stylesheet the pages use. The CSP allows it by hash,
// so it must be served byte for byte as written here.
const pageCSS = `body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f5f2;color:#1d1b18;margin:0;padding:48px 16px}main{max-width:560px;margin:0 auto;background:#fff;border:1px solid #e3e0da;border-radius:12px;padding:32px}h1{font-size:20px;margin:0 0 12px}p{line-height:1.5;margin:0 0 16px}.dest{font-family:ui-monospace,monospace;background:#f1efea;padding:2px 6px;border-radius:4px}fieldset{border:0;padding:0;margin:0 0 20px}label.opt{display:block;border:1px solid #e3e0da;border-radius:8px;padding:12px 14px;margin:0 0 8px;cursor:pointer}label.opt.off{opacity:.55;cursor:not-allowed}.meta{display:block;font-size:13px;color:#6b665e;margin-top:4px}.write{display:block;margin:0 0 20px;font-size:14px}button{background:#1d1b18;color:#fff;border:0;border-radius:8px;padding:10px 18px;font-size:15px;cursor:pointer}a{color:#9a4a2b}.small{font-size:13px;color:#6b665e}`

var styleHash = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}()

type messageView struct {
	Title   string
	Message string
	// LinkURL, when set, is a page on GitHub that fixes what Message describes.
	LinkURL  string
	LinkText string
}

type consentView struct {
	Action        string
	Destination   string
	AppName       string
	Installations []consentInstallation
	AskWrite      bool
	// WriteRefused says why changes cannot be offered, when write was asked for and the App only has read access.
	WriteRefused     string
	WriteSettingsURL string
	Consent          string
	InstallURL       string
}

var funcs = template.FuncMap{"css": func() template.CSS { return template.CSS(pageCSS) }} //nolint:gosec // G203: pageCSS is a constant

var messagePage = template.Must(template.New("message").Funcs(funcs).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>{{css}}</style></head>
<body><main><h1>{{.Title}}</h1><p>{{.Message}}</p>{{if .LinkURL}}<p><a href="{{.LinkURL}}" rel="noopener noreferrer">{{.LinkText}}</a></p>{{end}}</main></body></html>
`))

var consentPage = template.Must(template.New("consent").Funcs(funcs).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect GitHub to Marmot</title><style>{{css}}</style></head>
<body><main>
<h1>Connect GitHub to Marmot</h1>
<p>Marmot at <span class="dest">{{.Destination}}</span> is asking to read the GitHub repositories you can access. Only continue if you started this from that Marmot.</p>
{{if .Installations}}
<form method="post" action="{{.Action}}">
<input type="hidden" name="consent" value="{{.Consent}}">
<fieldset>
{{range $i, $in := .Installations}}
{{if or $in.TooMany (eq $in.ReadCount 0)}}
<label class="opt off"><input type="radio" name="installation" value="{{$in.ID}}" disabled> {{$in.Account}}
<span class="meta">{{if $in.TooMany}}More than 500 repositories: narrow the App's repository access on GitHub first.{{else}}You cannot access any repository in this installation.{{end}}</span></label>
{{else}}
<label class="opt"><input type="radio" name="installation" value="{{$in.ID}}" required> {{$in.Account}}
<span class="meta">{{$in.ReadCount}} {{if eq $in.ReadCount 1}}repository{{else}}repositories{{end}} you can access</span></label>
{{end}}
{{end}}
</fieldset>
{{if .AskWrite}}
<label class="write"><input type="checkbox" name="write"> Also let Marmot make changes, such as opening pull requests, in the repositories you can push to</label>
{{else if .WriteRefused}}
<p class="small">{{.WriteRefused}}{{if .WriteSettingsURL}} <a href="{{.WriteSettingsURL}}" rel="noopener noreferrer">Open the settings on GitHub</a>.{{end}} You can still connect so Marmot reads these repositories.</p>
{{end}}
<button type="submit">Connect</button>
</form>
<p class="small">Marmot only gets access to repositories you can access yourself. Not listed? <a href="{{.InstallURL}}">Install it on another account</a>.</p>
{{else}}
<p>{{.AppName}} is not installed on any GitHub account you can access.</p>
<p><a href="{{.InstallURL}}">Install it on GitHub</a>, then you will come back here.</p>
{{end}}
</main></body></html>
`))

func (s *Service) page(w http.ResponseWriter, status int, title, message string) {
	s.render(w, status, messagePage, messageView{Title: title, Message: message})
}

// render serves one of the flow's pages with a policy allowing only its own stylesheet and forms posting back here.
func (s *Service) render(w http.ResponseWriter, status int, t *template.Template, v any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; style-src '%s'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'", styleHash))
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	if err := t.Execute(w, v); err != nil {
		log.Error().Err(err).Msg("Rendering a GitHub App page failed")
	}
}
