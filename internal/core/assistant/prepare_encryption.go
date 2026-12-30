package assistant

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin/install"
)

const (
	encryptionOn     = 2 // the connection is encrypted
	encryptionProven = 4 // and the server proves who it is
)

// strengths are how much each value of a setting for encryption, or of an address that asks for it, protects a connection, written without case and signs. The page for a new pipeline has the same list, as it takes nothing weaker than it opens with either.
var strengths = map[string]int{
	"": 0, "disable": 0, "disabled": 0, "false": 0, "off": 0, "no": 0, "none": 0, "not": 0, "never": 0, "nein": 0, "nicht": 0, "0": 0,
	"preferred": 1, "prefer": 1, "allow": 1, "optional": 1,
	"require": encryptionOn, "required": encryptionOn, "skipverify": encryptionOn, "on": encryptionOn, "yes": encryptionOn, "1": encryptionOn, "enabled": encryptionOn, "mandatory": encryptionOn,
	"verifyca":   3,
	"verifyfull": encryptionProven, "verifyidentity": encryptionProven, "strict": encryptionProven, "true": encryptionProven,
}

// strengthOf is how much a value protects a connection. One nobody knows counts as encrypted, since taking it for less would send a password readable.
func strengthOf(value string) int {
	if strength, known := strengths[bare(value)]; known {
		return strength
	}
	return encryptionOn
}

var (
	anyAddress = regexp.MustCompile(`\S+://\S+`)
	schemeOf   = regexp.MustCompile(`(?i)([a-z][a-z0-9]*)(?:\+\w+)?://`)
	// namesEncryption is any mention of it: the words before it that may say no, how a name for it begins, and how that goes on
	namesEncryption = regexp.MustCompile(`(?i)((?:\b(?:no|not|non|never|cannot|without|ohne|kein\w*|nicht|\w+n['’]t|disabled?|skip|any|an?|the|be|been|is|use|used|using|over|via|with|need|for|support|have|yet|enable|require)[ \t_-]+)*)(?:\b|_|\b(?:(un|no|non|skip|disable)|pg|db|my|is|use|enable|require|enforce|force|start|m))(?:ssl|tls|encrypt)([\w-]*(?:[ \t]+mode\b)?)`)
	saysNo          = regexp.MustCompile(`(?i)\b(?:no|not|non|never|cannot|without|ohne|kein\w*|nicht|\w+n['’]t|disabled?|skip)(?:[ \t_-]|$)`)
	// asValue is what stands behind such a name: given to it, or as the next word
	asValue = regexp.MustCompile(`(?i)^["'` + "`" + `]?(?:(\s*(?:[:={]|\b(?:is|to|ist)\b)[\s:={"'` + "`" + `]*)|[ \t]+)([\w-]+(?:['’]t)?)`)
	// aboutCertificate is a setting for the certificate, which only an encrypted connection has
	checksIt         = regexp.MustCompile(`(?i)(?:verify|check|validate)[_-]?$`)
	aboutCertificate = regexp.MustCompile(`(?i)verif|cert|ca\b|key|valid|reject|host`)
	// saysHTTPS is the word by itself, not the start of an address, and saysItsPort a port that only https has
	saysHTTPS   = regexp.MustCompile(`(?i)(?:\b(no|not|without|ohne|kein)\s+)?\bhttps(?:$|[^:\w])`)
	saysItsPort = regexp.MustCompile(`(?i)\bport\b\W{0,3}(?:is\s+)?8?443\b`)
)

// encryptionAsked is how strongly a person asked for an encrypted connection to a source, and the value they gave. An address on its host speaks for itself, then the words around it, and then any other address of the same source, as its host may have been corrected. Asking for too much fails a test, and asking for too little sends a password readable.
func encryptionAsked(words string, at place, sameSource func(scheme string) bool) (level int, value string) {
	var own, others []string
	rest := anyAddress.ReplaceAllStringFunc(words, func(address string) string {
		if at.host != "" && wrote(address, at.host) {
			own = append(own, address)
		} else if scheme := schemeOf.FindStringSubmatch(address); scheme != nil && sameSource(scheme[1]) {
			others = append(others, address)
		}
		return " "
	})
	// A name such as ssl.internal asks for nothing
	host := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(at.host))
	said := false
	for from, text := range []string{strings.Join(own, "\n"), rest, strings.Join(others, "\n")} {
		if at.host != "" {
			text = host.ReplaceAllString(text, " ")
		}
		// What another address asked for counts only when neither this one nor the words say anything
		if level > 0 || said && from == 2 {
			break
		}
		var here bool
		level, value, here = asksIn(text)
		said = said || here
	}
	if at.scheme == "https" {
		level = max(level, encryptionOn)
	}
	return level, value
}

// asksBeside reports whether a person asks for encryption in words of their own beside an address, as in "http://bi.internal, but over https".
func asksBeside(words, host string) bool {
	rest := regexp.MustCompile(`(?i)`+regexp.QuoteMeta(host)).ReplaceAllString(anyAddress.ReplaceAllString(words, " "), " ")
	level, _, _ := asksIn(rest)
	return level >= encryptionOn || webEncrypted(rest, 0)
}

// asksIn is the most that a text asks for, and whether it says anything about encryption.
func asksIn(text string) (level int, value string, said bool) {
	for _, m := range namesEncryption.FindAllStringSubmatchIndex(text, -1) {
		said = true
		before, goesOn := text[m[2]:m[3]], text[m[6]:m[7]]
		no := (len(saysNo.FindAllString(before, -1))+min(m[5]-m[4], 1))%2 == 1
		given, v := false, ""
		if next := asValue.FindStringSubmatch(text[m[1]:]); next != nil {
			given, v = next[1] != "", bare(next[2])
			if strings.HasSuffix(v, "nt") && strings.ContainsAny(next[2], "'’") {
				v = "not"
			}
		}
		_, known := strengths[v]
		strength := strengthOf(v)
		switch {
		case aboutCertificate.MatchString(goesOn) || checksIt.MatchString(text[max(0, m[0]-10):m[0]]):
			strength, v = encryptionOn, ""
		case v == "" || !given && v == "no": // nothing follows, or something else begins, as in "with TLS, no password"
			strength, v = encryptionOn, ""
			if no {
				strength = 0
			}
		case no && !known:
			strength, v = 0, ""
		case no:
			strength, v = encryptionOn, "" // "never sslmode=disable"
		case !known:
			v = ""
		case v == "true":
			strength = encryptionOn // most programs mean no more by it, and a plugin that does has the very word
		}
		if strength > level || strength == level && value == "" && strength > 0 {
			level, value = strength, v
		}
	}
	return level, value, said
}

// protocolOf reports whether an address of a scheme is one of a plugin's sources, by the plugin it means or one with the same setting for encryption, as those speak the same protocol.
func (s *Sources) protocolOf(plugin string) func(scheme string) bool {
	return func(scheme string) bool {
		scheme = strings.ToLower(scheme)
		if d := s.Declarations[plugin]; d != nil && slices.Contains(d.Schemes, scheme) {
			return true
		}
		other := s.called(scheme)
		a, b := s.connects(plugin).Encrypts, s.connects(other).Encrypts
		return other == plugin || other != "" && a != nil && b != nil && a.Setting == b.Setting && len(a.Values) > 0 && len(b.Values) > 0
	}
}

// webEncrypted reports whether a web address nobody gave a scheme is an https one, by its port or the person's words.
func webEncrypted(words string, port int) bool {
	return port == 443 || port == 8443 || saysItsPort.MatchString(words) || slices.ContainsFunc(saysHTTPS.FindAllStringSubmatch(words, -1), func(m []string) bool { return m[1] == "" })
}

// stricterFor is the value that gives a plugin's connection the encryption asked for, empty when its page opens with as much, and what the model hears when the page cannot give it.
func stricterFor(e *install.Encryption, level int, value string) (stricter string, note fixedWords) {
	const tell fixedWords = "The person asked for an encrypted connection, and "
	if e == nil {
		if level < encryptionOn {
			return "", ""
		}
		return "", tell + "the page has no setting for that filled in: tell them to look for it there."
	}
	if len(e.Values) == 0 {
		if level < encryptionOn || strengthOf(e.Opens) > 0 {
			return "", ""
		}
		return "true", ""
	}
	offered := slices.Clone(e.Values)
	slices.SortStableFunc(offered, func(a, b string) int { return strengthOf(a) - strengthOf(b) })
	if at := slices.IndexFunc(offered, func(v string) bool { return value != "" && bare(v) == value }); at >= 0 {
		value = offered[at]
	} else {
		value = offered[len(offered)-1]
		if at := slices.IndexFunc(offered, func(v string) bool { return strengthOf(v) >= level }); at >= 0 {
			value = offered[at]
		} else {
			note = tell + "this plugin cannot check the server's certificate as they asked: tell them."
		}
		if level < encryptionOn && strengthOf(value) > level {
			return "", "" // encrypted only if the server can is no reason to insist
		}
	}
	if strengthOf(value) <= strengthOf(e.Opens) {
		return "", note
	}
	return value, note
}
