package githubapp

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
)

const (
	// flowCookieName carries one connect's state and PKCE verifier between GitHub's redirects.
	flowCookieName = "marmot_github_app_flow"
	maxFormBody    = 4 << 20
)

// The browser routes of a connect. None carries Marmot's bearer token, being navigations to and from GitHub, so each is bound to the sealed session the signed-in user's connect started and to a cookie set on the way.

// HandleConnect starts signing the user in to GitHub for the session in the URL.
func (s *Service) HandleConnect(w http.ResponseWriter, r *http.Request) {
	sealed := r.URL.Query().Get("s")
	var sess session
	if err := s.keys.open(purposeSession, sealed, &sess, s.now()); err != nil {
		s.page(w, http.StatusBadRequest, "This link has expired", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	s.authorize(w, r, sealed, &sess)
}

// flowCookie binds GitHub's redirect back to the browser that left.
type flowCookie struct {
	State    string `json:"st"`
	Verifier string `json:"v"`
	Session  string `json:"s"`
}

func (s *Service) authorize(w http.ResponseWriter, r *http.Request, sealedSession string, sess *session) {
	rec, _, err := s.current(r.Context())
	if err != nil || rec == nil || rec.AppID != sess.AppID {
		s.page(w, http.StatusConflict, "The GitHub App changed", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	base, ok := origin(sess.ReturnURL)
	if !ok {
		s.page(w, http.StatusBadRequest, "Something went wrong", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	state, err := randomToken()
	if err != nil {
		s.page(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	verifier, err := randomToken()
	if err != nil {
		s.page(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	cookie, err := s.keys.sealValue(purposeCookie, flowCookie{State: state, Verifier: verifier, Session: sealedSession}, flowTTL, s.now())
	if err != nil {
		s.page(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	setCookie(w, base, flowCookieName, cookie, int(flowTTL.Seconds()))
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {rec.ClientID},
		"redirect_uri":          {base + BasePath + "/oauth"},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"allow_signup":          {"false"},
	}
	http.Redirect(w, r, s.webURL+"/login/oauth/authorize?"+q.Encode(), http.StatusSeeOther)
}

func (s *Service) readFlowCookie(r *http.Request) (*flowCookie, *session, bool) {
	c, err := r.Cookie(flowCookieName)
	if err != nil {
		return nil, nil, false
	}
	var fc flowCookie
	if err := s.keys.open(purposeCookie, c.Value, &fc, s.now()); err != nil {
		return nil, nil, false
	}
	var sess session
	if err := s.keys.open(purposeSession, fc.Session, &sess, s.now()); err != nil {
		return nil, nil, false
	}
	return &fc, &sess, true
}

// HandleSetup is where GitHub sends someone who has just installed the App. With a connect under way it carries on signing in; otherwise there is nothing to continue.
func (s *Service) HandleSetup(w http.ResponseWriter, r *http.Request) {
	fc, sess, ok := s.readFlowCookie(r)
	if !ok {
		s.page(w, http.StatusOK, "GitHub App installed", "Go back to Marmot and click Connect to GitHub to finish connecting.")
		return
	}
	s.authorize(w, r, fc.Session, sess)
}

// consent is the sealed list of what the user may choose from, posted back with their choice.
type consent struct {
	State         string                `json:"st"`
	Session       string                `json:"s"`
	Installations []consentInstallation `json:"i"`
	Person        account               `json:"p"`
}

type consentInstallation struct {
	ID          int64  `json:"id"`
	Account     string `json:"a"`
	AccountType string `json:"t"`
	Read        []byte `json:"r"`
	Write       []byte `json:"w"`
	ReadCount   int    `json:"rc"`
	WriteCount  int    `json:"wc"`
	TooMany     bool   `json:"x,omitempty"`
}

// HandleOAuth is the App's callback URL. It lists the installations and repositories the signed-in user can reach, then finishes straight away when there is only one way to go, or asks.
func (s *Service) HandleOAuth(w http.ResponseWriter, r *http.Request) {
	fc, sess, ok := s.readFlowCookie(r)
	if !ok {
		s.page(w, http.StatusBadRequest, "This sign-in has expired", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	base, ok := origin(sess.ReturnURL)
	if !ok {
		s.page(w, http.StatusBadRequest, "Something went wrong", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(fc.State)) != 1 {
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadRequest, "This sign-in could not be verified", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadRequest, "GitHub did not authorise Marmot", "Go back to Marmot and try again if you meant to connect.")
		return
	}
	rec, gh, err := s.current(r.Context())
	if err != nil || rec == nil || rec.AppID != sess.AppID {
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusConflict, "The GitHub App changed", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	userToken, err := gh.exchange(r.Context(), q.Get("code"), fc.Verifier, base+BasePath+"/oauth")
	if err != nil {
		log.Warn().Err(err).Msg("GitHub App code exchange failed")
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadGateway, "GitHub sign-in failed", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	// The user's token is used for these questions only and then dropped; it is never stored or logged.
	installs, err := gh.userInstallations(r.Context(), userToken)
	if err != nil {
		log.Warn().Err(err).Msg("Listing GitHub App installations failed")
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadGateway, "Could not read your GitHub installations", "Try again in a moment.")
		return
	}
	person, err := gh.user(r.Context(), userToken)
	if err != nil {
		log.Warn().Err(err).Msg("Reading who connects GitHub failed")
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadGateway, "Could not read your GitHub account", "Try again in a moment.")
		return
	}
	ci := make([]consentInstallation, 0, len(installs))
	for _, in := range installs {
		c := consentInstallation{ID: in.ID, Account: in.Account, AccountType: in.AccountType, TooMany: in.TooMany}
		if !in.TooMany {
			var read, write []int64
			for _, repo := range in.Repos {
				read = append(read, repo.ID)
				if repo.Push {
					write = append(write, repo.ID)
				}
			}
			c.Read, c.Write = packIDs(read), packIDs(write)
			c.ReadCount, c.WriteCount = len(read), len(write)
		}
		ci = append(ci, c)
	}

	// One installation the user can use and no write to ask about: nothing to choose, so the connect finishes here.
	var usable []*consentInstallation
	for i := range ci {
		if !ci[i].TooMany && ci[i].ReadCount > 0 {
			usable = append(usable, &ci[i])
		}
	}
	if len(usable) == 1 && len(ci) == 1 && !sess.Write {
		s.finish(w, r, base, sess, rec.AppID, usable[0], *person, false)
		return
	}

	token, err := s.keys.sealValue(purposeConsent, consent{State: fc.State, Session: fc.Session, Installations: ci, Person: *person}, flowTTL, s.now())
	if err != nil {
		s.page(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	view := consentView{
		Action:        BasePath + "/confirm",
		Destination:   strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://"),
		AppName:       rec.Name,
		Installations: ci,
		AskWrite:      sess.Write,
		Consent:       token,
		InstallURL:    s.installURL(rec),
	}
	if sess.Write {
		// An App with read-only access cannot open pull requests, so the page says how to grant it rather than offering a choice that would fail later.
		if why, _ := s.appRefusesWrite(r.Context(), gh, rec); why != nil {
			view.AskWrite = false
			view.WriteRefused = why.message(false)
			view.WriteSettingsURL = why.url
		}
	}
	s.render(w, http.StatusOK, consentPage, view)
}

// HandleConfirm takes the user's choice from the consent page.
func (s *Service) HandleConfirm(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		s.page(w, http.StatusBadRequest, "Something went wrong", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	fc, sess, ok := s.readFlowCookie(r)
	if !ok {
		s.page(w, http.StatusBadRequest, "This sign-in has expired", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	base, ok := origin(sess.ReturnURL)
	if !ok {
		s.page(w, http.StatusBadRequest, "Something went wrong", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	var c consent
	if err := s.keys.open(purposeConsent, r.PostForm.Get("consent"), &c, s.now()); err != nil ||
		subtle.ConstantTimeCompare([]byte(c.State), []byte(fc.State)) != 1 || c.Session != fc.Session {
		clearCookie(w, base, flowCookieName)
		s.page(w, http.StatusBadRequest, "This sign-in could not be verified", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	chosen, err := strconv.ParseInt(r.PostForm.Get("installation"), 10, 64)
	if err != nil {
		s.page(w, http.StatusBadRequest, "Choose an account", "Go back and choose which GitHub account to connect.")
		return
	}
	var in *consentInstallation
	for i := range c.Installations {
		if c.Installations[i].ID == chosen {
			in = &c.Installations[i]
		}
	}
	if in == nil || in.TooMany || in.ReadCount == 0 {
		s.page(w, http.StatusBadRequest, "That account cannot be connected", "Go back and choose another account.")
		return
	}
	write := sess.Write && r.PostForm.Get("write") == "on"
	if write && in.WriteCount > 0 {
		if rec, gh, err := s.current(r.Context()); err == nil && rec != nil && rec.AppID == sess.AppID {
			if why := s.checkWrite(r.Context(), gh, rec, in.ID); why != nil {
				s.render(w, http.StatusConflict, messagePage, messageView{
					Title: "Write access is not granted", Message: why.message(false) + " Go back to connect without changes, or connect again once write access is granted.",
					LinkURL: why.url, LinkText: "Open the settings on GitHub",
				})
				return
			}
		}
	}
	s.finish(w, r, base, sess, sess.AppID, in, c.Person, write)
}

// finish seals the chosen installation and sends the browser to the connect callback, which hands it to the form that opened the window.
func (s *Service) finish(w http.ResponseWriter, r *http.Request, base string, sess *session, appID int64, in *consentInstallation, person account, write bool) {
	res := result{AppID: appID, ID: in.ID, Account: in.Account, AccountType: in.AccountType, Read: in.Read, PersonID: person.ID, Person: person.Login}
	if write && in.WriteCount > 0 {
		res.Write = in.Write
	}
	code, err := s.keys.sealValue(purposeResult, res, flowTTL, s.now())
	if err != nil {
		s.page(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	clearCookie(w, base, flowCookieName)
	ret, err := url.Parse(sess.ReturnURL)
	if err != nil {
		s.page(w, http.StatusBadRequest, "Something went wrong", "Go back to Marmot and click Connect to GitHub again.")
		return
	}
	ret.RawQuery = url.Values{"code": {code}, "state": {sess.ClientState}}.Encode()
	log.Info().Int64("installation", in.ID).Bool("write", res.Write != nil).Msg("GitHub App installation chosen")
	http.Redirect(w, r, ret.String(), http.StatusSeeOther)
}

func (s *Service) installURL(rec *record) string {
	return s.webURL + "/apps/" + url.PathEscape(rec.Slug) + "/installations/new"
}

// setCookie scopes a flow cookie to BasePath, Secure whenever Marmot is served over https. Plain http is only for a Marmot on the machine it is used from, which browsers treat as secure anyway.
func setCookie(w http.ResponseWriter, base, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is off only for plain http on the local machine, see above
		Name: name, Value: value, Path: BasePath, MaxAge: maxAge,
		Secure: strings.HasPrefix(base, "https://"), HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, base, name string) {
	setCookie(w, base, name, "", -1)
}
