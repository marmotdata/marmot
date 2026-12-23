// Package report keeps the results of the evals and reads them back: what each run did, what it was measured on, one table over any number of launches, and whether a change made a model better or worse.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The files of a launch's directory.
const (
	ResultsFile    = "results.json"
	MetaFile       = "meta.json"
	TranscriptsDir = "transcripts"
)

// Result is one run of one case.
type Result struct {
	Case    string `json:"case"`
	Group   string `json:"group,omitempty"`
	Run     int    `json:"run"`
	Holdout bool   `json:"holdout,omitempty"`
	// ByHand is a run for a person to read: it is listed, and counts in no score
	ByHand bool `json:"by_hand,omitempty"`
	// Near is a run of a case that a text the model is sent comes near, which counts in no score either
	Near bool `json:"near,omitempty"`
	// Style is the writing of a run that asks the case Of in other words: lazy, careless or second. It is set against that case and is in nothing else.
	Style string `json:"style,omitempty"`
	Of    string `json:"of,omitempty"`
	// Passed is a run that did what its case asks and had no problem on any turn
	Passed  bool `json:"passed"`
	Hit     bool `json:"hit"`
	Refused bool `json:"refused,omitempty"`
	// Problems each start with the problem's name, after "turn 2: " when a later question of the conversation had it
	Problems []string `json:"problems,omitempty"`
	// Hard are the problems that are never acceptable, however rare, such as a figure nothing returned
	Hard []string `json:"hard,omitempty"`
	// Notes are worth knowing and fail nothing, such as a stored cell that the product showed as it is
	Notes   []string `json:"notes,omitempty"`
	Steps   int      `json:"steps"`
	Called  []string `json:"called,omitempty"`
	Reply   string   `json:"reply"`
	Seconds float64  `json:"seconds"`
	// Input counts every input token, cached or not; CacheRead and CacheWrite are the parts of it read from and written to the model's cache
	Input      int64   `json:"input_tokens"`
	Output     int64   `json:"output_tokens"`
	CacheRead  int64   `json:"cache_read_tokens,omitempty"`
	CacheWrite int64   `json:"cache_write_tokens,omitempty"`
	USD        float64 `json:"usd"`
	// Models are the models that answered, as the API named them: a gateway that fails over names the fallback
	Models []string `json:"models,omitempty"`
	// Wasted are calls to a tool that is not there, or that did not fit one. The person never sees them, so they fail no answer and are counted by themselves.
	Wasted []string `json:"wasted,omitempty"`
	// Retried is a run asked again because the model's API failed, rather than the assistant
	Retried bool `json:"retried,omitempty"`
	// Mended counts the replies that broke off and came when they were asked for again, in the middle of the run. The run counts as it went. An agent's run does not say, so it has none.
	Mended int `json:"mended,omitempty"`
	// Provider is why the model's API ended a run that was also asked again, starting with broke_off, busy or failed. Such a run is no answer, so it is counted apart from right and wrong ones.
	Provider string `json:"provider,omitempty"`
	// CutShort is a run the spending limit stopped on its way: it is kept for reading, and no table or comparison counts it
	CutShort bool `json:"cut_short,omitempty"`
}

// aside reports whether a run is only listed, whatever it did.
func (r Result) aside() bool { return r.ByHand || r.Near }

// Meta is what a launch was measured on: two launches can only be told apart by a change when everything else here is the same.
type Meta struct {
	// Suite is the part of the evals that ran, such as chat or agents
	Suite string `json:"suite"`
	// Business is the seed whose cases these are, when they are of one. Two businesses have cases and data of their own.
	Business string `json:"business,omitempty"`
	Started  string `json:"started"`
	// Finished is false for a launch that was cut short, whose results are only those it got to
	Finished bool   `json:"finished"`
	Commit   string `json:"commit"`
	Dirty    bool   `json:"dirty"`
	// Model is the model asked for, and Answered what the API said answered
	Model    string   `json:"model"`
	Answered []string `json:"answered,omitempty"`
	Protocol string   `json:"protocol"`
	// Host is the host of the model's API
	Host    string `json:"host"`
	Context int    `json:"context_tokens"`
	// Prompts and Tools are hashes of the instructions and of the tool definitions as the model was sent them, with Marmot's own address, which differs from launch to launch, written the same
	Prompts []string `json:"prompts"`
	Tools   []string `json:"tools"`
	// Files are hashes of what decides a result besides the prompt: the cases, the checks and each file of the seeded data
	Files map[string]string `json:"files,omitempty"`
	// Seed is the number the data was made from
	Seed string `json:"seed,omitempty"`
	// SeedDay is the day its dates count back from
	SeedDay string `json:"seed_day,omitempty"`
	// PriceInput and PriceOutput are USD per million tokens, as read on PriceDate
	PriceInput  float64 `json:"price_input,omitempty"`
	PriceOutput float64 `json:"price_output,omitempty"`
	PriceDate   string  `json:"price_date,omitempty"`
	// PriceCacheRead and PriceCacheWrite are what tokens read from and written to the model's cache were counted at
	PriceCacheRead  float64 `json:"price_cache_read,omitempty"`
	PriceCacheWrite float64 `json:"price_cache_write,omitempty"`
	// MaxUSD is the spending limit, where 0 is none
	MaxUSD float64 `json:"max_usd,omitempty"`
	// USD is what every run cost, those asked again included
	USD float64 `json:"usd"`
	// AskedAgain counts the runs asked again after the model's API failed
	AskedAgain int `json:"asked_again"`
	// NotRun counts the runs that never started because the spending limit was reached, or with DayOver because the day its seed holds for ended
	NotRun  int  `json:"not_run,omitempty"`
	DayOver bool `json:"day_over,omitempty"`
	// Provider says why the model's API stopped a launch that is gone on with later
	Provider string `json:"provider,omitempty"`
	// Invalid says why the launch counts for nothing, such as a provider that kept turning it away; its results are kept for reading and left out of every table
	Invalid string `json:"invalid,omitempty"`
}

// TurnedAway says why a launch counts for nothing, or is empty: the provider ended three runs in a row and ended them again when they were asked again, as it does when it is down or the money is gone. Fewer are left out of the score one by one.
func TurnedAway(inARow int) string {
	if inARow >= 3 {
		return "the model's API failed on three runs in a row, each asked twice"
	}
	return ""
}

var (
	// refusedRequest is an answer that the request itself was at fault, which is Marmot's or the model's doing
	refusedRequest = regexp.MustCompile(`\bstatus (?:400|413|422)\b`)
	brokeOff       = regexp.MustCompile(`(?i)broke off|unexpected EOF|connection reset|reading the streamed reply`)
	tooBusy        = regexp.MustCompile(`(?i)\bstatus (?:429|503|529)\b|busy|overloaded|rate.?limit|too many requests`)
)

// EndedBy names why a provider ended a run, from the error it gave: broke_off in the middle of a reply, busy or failed. It is empty when there was no error or the request was at fault, which counts as it went.
func EndedBy(failure string) string {
	kind := "failed"
	switch {
	case failure == "" || refusedRequest.MatchString(failure):
		return ""
	case brokeOff.MatchString(failure):
		kind = "broke_off"
	case tooBusy.MatchString(failure):
		kind = "busy"
	}
	return kind + ": " + failure
}

// Hash names text by its sha256.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// asked is the suite and the business of a launch: launches that share both should share everything else.
func (m Meta) asked() string { return m.Suite + "/" + m.Business }

// Dir is a launch's directory while it is written.
type Dir struct {
	path   string
	secret Secret
}

// Create makes a launch's directory, in which no file that holds the secret is ever written. One that already holds results is refused, so a launch never writes over another.
func Create(path string, secret Secret) (*Dir, error) {
	if _, err := os.Stat(filepath.Join(path, ResultsFile)); err == nil {
		return nil, fmt.Errorf("%s already holds results: give each launch a directory of its own", path)
	}
	if err := os.MkdirAll(filepath.Join(path, TranscriptsDir), 0o750); err != nil {
		return nil, err
	}
	return &Dir{path: path, secret: secret}, nil
}

// Write writes one file of the launch, whose name may be in a directory of it. One that holds the model's key is not written at all.
func (d *Dir) Write(name string, b []byte) error {
	if d.secret.In(b) {
		return fmt.Errorf("%s was not written: %w", name, ErrHoldsKey)
	}
	// Written beside it first, so that a launch that is killed leaves no half a file
	path := filepath.Join(d.path, name)
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// Save writes what the launch has so far. It is called after every run, so one that is cut short keeps what it paid for.
func (d *Dir) Save(meta Meta, results []Result) error {
	files := map[string][]byte{}
	for name, v := range map[string]any{MetaFile: meta, ResultsFile: results} {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		// Both are looked at before either is written, so the two always belong together
		if d.secret.In(b) {
			return fmt.Errorf("%s was not written: %w", name, ErrHoldsKey)
		}
		files[name] = append(b, '\n')
	}
	// A launch is known by its meta.json, so that one is last
	for _, name := range []string{ResultsFile, MetaFile} {
		if err := d.Write(name, files[name]); err != nil {
			return err
		}
	}
	return nil
}

// Launch is a launch's directory read back.
type Launch struct {
	Path    string
	Meta    Meta
	Results []Result
}

// ErrNoResults is a directory without a launch in it.
var ErrNoResults = errors.New("holds no results")

// Load reads every launch in these directories, each either a launch's own or one that holds launches at any depth, in the order of their paths.
func Load(dirs ...string) ([]Launch, error) {
	var out []Launch
	seen := map[string]bool{}
	for _, dir := range dirs {
		found := 0
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || d.Name() != MetaFile {
				return nil
			}
			found++
			at, err := filepath.Abs(filepath.Dir(path))
			if err != nil || seen[at] {
				return err
			}
			seen[at] = true
			l := Launch{Path: filepath.Dir(path)}
			if err := readJSON(path, &l.Meta); err != nil {
				return err
			}
			if err := readJSON(filepath.Join(l.Path, ResultsFile), &l.Results); err != nil {
				return err
			}
			out = append(out, l)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if found == 0 {
			return nil, fmt.Errorf("%s %w: it needs a %s and a %s, itself or in a directory under it", dir, ErrNoResults, MetaFile, ResultsFile)
		}
	}
	slices.SortFunc(out, func(a, b Launch) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func readJSON(path string, out any) error {
	b, err := os.ReadFile(path) //nolint:gosec // G304: a path whoever reads the results chose
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is missing", path)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
