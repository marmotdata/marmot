package dataquery

import (
	"errors"
	"maps"
	"regexp"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Plugins pass an error on as text, and a database quotes values of its tables in it. So a refused sign-in is known by codes, each looked for only where its driver or plugin puts it and no value can be, and by words only in an error from connecting, when nothing was read yet.

// phases are the plugin's own words for what it was doing, which come before anything a system said.
const phases = "^(?:[a-z][^:\"'`0-9]*: )*"

var (
	// connecting begins an error from before a session was there.
	connecting = regexp.MustCompile(phases + `(?:connecting to |failed to connect to |pinging |dial tcp|unable to open tcp connection |mssql: login error:|ORA-12[1-6]\d\d:)`)
	// refusedWords mean a refused sign-in in an error from connecting. A number after a colon or point is a port or part of an address.
	refusedWords = regexp.MustCompile(`(?i)\b(?:unauthori[sz]ed|unauthenticated|invalid_grant|authentication (?:failed|failure)|access denied for user|login failed|(?:invalid|incorrect|wrong|bad) (?:credentials|password|api[ _-]?key|username or password|user(?:name)?/password))\b|SQLSTATE 28|(?:^|[^:.\w])401\b`)

	// sqlError is a database's answer with a code of its own, which alone decides.
	sqlError = regexp.MustCompile(`\(SQLSTATE \w{5}\)|` + phases + `(?:Error \d{4,}|code: \d+,|mssql:|ORA-\d|pq:|ERROR:)`)
	// sqlRefused has that code for a refused sign-in: SQLSTATE class 28, which pgx puts last and MySQL's driver first, ClickHouse's 516 and Oracle's 1017.
	sqlRefused = regexp.MustCompile(`\(SQLSTATE 28\w{3}\)\s*$|` + phases + `(?:Error \d+ \(28\w{3}\):|code: 516,|ORA-01017:)`)

	// answered401 is the status 401 as plugins, drivers and gRPC write it, looked for only outside what is quoted.
	answered401 = regexp.MustCompile(`\b(?:HTTP|status(?: code)?|answered|returned|failed) \(?401\b|googleapi: Error 401:|\bcode = Unauthenticated\b|` +
		phases + `(?:[A-Z][^:]*|trello): 401\b|(?:^|[ :])/\S*: Unauthorized(?:$|[:.])|^Unauthorized$|the server has asked for the client to provide credentials`)
	// aside is a whole quote, and openQuote where one starts that may not be whole. An apostrophe in a word starts none.
	aside     = regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|`[^`]*`")
	openQuote = regexp.MustCompile("[\"`\n]|(?:^|\\W)'")
)

// ofTheStatement is an answer about what was asked or what a value holds, known by its code or by how the system begins it. It quotes the statement and the value, which whoever asked needs to put it right.
var ofTheStatement = regexp.MustCompile(`(?s)\(SQLSTATE (?:22\w{3}|42601)\)\s*$|` + phases + `(?:Error (?:\d+ \(22\w{3}\)|1064 \(42000\)):` +
	`|code: (?:6|27|38|41|43|44|46|47|53|60|62|72|115|179|184|215|386|675|676),` +
	`|mssql: (?:Conversion failed|Error converting|Incorrect syntax) ` +
	`|googleapi: Error 400: .*, invalidQuery\s*$|\{Location: .*; Reason: "invalidQuery"\}\s*$` +
	`|trino: query failed \(200 OK\): "USER_ERROR: (?:line \d+:\d+: |Cannot cast )` +
	`|Snowflake answered \d+: .*\(code 100\d{3}\)\s*$` +
	`|\[(?:CAST|PARSE)_[\w.]+\] )`)

// fromAnother is where ClickHouse names the server of a cluster that gave the answer.
const fromAnother = "Received from "

// SignInRefused reports whether err is a system that did not accept the account or secret it was sent, as opposed to one that knows them and does not let them. It is false when that is not sure.
func SignInRefused(err error) bool {
	if err == nil || errors.As(err, new(*pluginsdk.CertificateError)) {
		return false
	}
	st, ok := status.FromError(err)
	if ok && st.Code() == codes.Unauthenticated {
		return true
	}
	return refusedSignIn(pluginMessage(err))
}

func refusedSignIn(said string) bool {
	switch {
	case connecting.MatchString(said):
		return refusedWords.MatchString(said)
	case sqlError.MatchString(said):
		return sqlRefused.MatchString(said)
	}
	head := aside.ReplaceAllString(said, "")
	if i := openQuote.FindStringIndex(head); i != nil {
		head = head[:i[0]]
	}
	return answered401.MatchString(head)
}

// SignInError is a query a source did not accept Marmot's sign-in for. It reads as the error it holds.
type SignInError struct{ Err error }

func (e *SignInError) Error() string { return e.Err.Error() }

func (e *SignInError) Unwrap() error { return e.Err }

const quoted = "(?:\"[^\"]*\"|'[^']*'(?:@'[^']*')?|`[^`]*`)"

// named finds what may be the account or address a pipeline uses. What the first group holds stays.
var named = []*regexp.Regexp{
	regexp.MustCompile(`()\b[\w.+-]+@[\w.-]+\.gserviceaccount\.com\b`),
	regexp.MustCompile(`(?i)(\b(?:user(?:name)?|account|login|principal)(?:: ?|=| ))[\w.+-]+@[\w-]+(?:\.[\w-]+)+`),
	regexp.MustCompile(`(https?://)[^\s"'/]+`),
	regexp.MustCompile(`()\b\d{1,3}(?:\.\d{1,3}){3}\b(?::\d+)?`),
	regexp.MustCompile(`()\[[0-9a-fA-F.%]*:[0-9a-fA-F.%]*:[0-9a-fA-F:.%]*\](?::\d+)?`),
	regexp.MustCompile(`()\b[\w-]+(?:\.[\w-]+)*\.[a-zA-Z][\w-]*:\d{2,5}\b`),
	regexp.MustCompile(`(\b` + fromAnother + `)[^\s…]+`),
	regexp.MustCompile(`(?i)(\b(?:lookup|dial tcp) )[^\s:…]+`),
	regexp.MustCompile(`(?i)(\b(?:user(?:name)?|account|login|role|principal|host|server)(?:: ?|=| | at ))` + quoted),
	regexp.MustCompile(`()'[^']*'@'[^']*'`),
	regexp.MustCompile(`(?i)(\b(?:user|account|principal|role(?:s|\(s\))?)(?:: ?| ))\[[^\]]*\]`),
	regexp.MustCompile(`(?i)(\b(?:user(?:name)?|account|login|role|principal|host|server)=)[^\s,;)…]+`),
	regexp.MustCompile(`(\b(?:for|to|by|as) (?:user|account|login|role) )[^\s"'` + "`" + `,;:)…]+`),
	regexp.MustCompile(`(\bUser:? )[^\s"'…]+( (?:is|does|has|cannot|can|was|already)\b)`),
	regexp.MustCompile(`(\buser )[^\s"'…]+( lacks\b)`),
	regexp.MustCompile(`()[^\s"'…]+(: (?:Not enough privileges|Authentication failed)\b)`),
}

// ForAReader is what a system said in err, for someone who may not manage pipelines: they are not to learn the account or address a pipeline uses. What is known to be about the sign-in or the connection is said in Marmot's words, what is about their statement stays as it is, and anything else has names of accounts and addresses taken out.
func ForAReader(err error) string { return forAReader(pluginMessage(err), SignInRefused(err)) }

func forAReader(said string, refused bool) string {
	switch {
	case refused:
		return "the source did not accept the pipeline's sign-in"
	case connecting.MatchString(said):
		return "Marmot could not connect to the source"
	case ofTheStatement.MatchString(said) && !strings.Contains(said, fromAnother):
		return said
	}
	return WithoutNames(said)
}

// WithoutNames is said with names of accounts and addresses taken out.
func WithoutNames(said string) string {
	for _, name := range named {
		said = name.ReplaceAllString(said, "${1}…${2}")
	}
	return said
}

// HideSignIn takes out of a logged query what its source said of the account and address its pipeline uses. For a reader who may not manage pipelines.
func (q *Query) HideSignIn() {
	hide := func(said string) string {
		if refusedSignIn(said) {
			return "The source did not accept the pipeline's sign-in."
		}
		return forAReader(said, false)
	}
	if q.Error != nil {
		hidden := hide(*q.Error)
		q.Error = &hidden
	}
	if reason, ok := q.DecisionDetail["reason"].(string); ok && q.OutcomeReason == ReasonSourceError {
		q.DecisionDetail = maps.Clone(q.DecisionDetail)
		q.DecisionDetail["reason"] = hide(reason)
	}
}
