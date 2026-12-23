package chat

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrEmpty means a message has nothing to show.
var ErrEmpty = errors.New("the message is empty")

// Limits is what one platform's message may hold. Lengths are in characters unless a field says otherwise, and zero means the platform has no such limit.
type Limits struct {
	// Text is the longest Outgoing.Text, as Size counts it.
	Text int
	// Size counts text as the platform does once it is rendered. Nil counts the characters a reader sees.
	Size func(text, linkBase string) int
	// Title, Body, Fields, FieldLabel and FieldValue bound a card's parts, and Card all of them together with its table.
	Title, Body, Fields, FieldLabel, FieldValue, Card int
	// Buttons is the most a message may carry, a card's own link included.
	Buttons, ButtonLabel int
	// ButtonBytes is the most bytes the platform carries for a button.
	ButtonBytes int
	// URL is the longest address a button may open.
	URL int
	// EditInterval is the shortest time between two edits in a direct message, and GroupEditInterval elsewhere.
	EditInterval, GroupEditInterval time.Duration
	// Check refuses what the other fields cannot express, such as a count of blocks. It may be nil.
	Check func(Outgoing) error
}

// TextSize counts text as the platform does.
func (l Limits) TextSize(text, linkBase string) int {
	if l.Size != nil {
		return l.Size(text, linkBase)
	}
	return utf8.RuneCountInString(Visible(text, linkBase))
}

// Interval is the shortest time between two edits.
func (l Limits) Interval(direct bool) time.Duration {
	if !direct && l.GroupEditInterval > 0 {
		return l.GroupEditInterval
	}
	return l.EditInterval
}

// SplitText splits text into at most n messages the platform takes, and says whether there was more.
func (l Limits) SplitText(text, linkBase string, n int) ([]string, bool) {
	return Split(text, l.Text, n, func(s string) int { return l.TextSize(s, linkBase) })
}

// TooLargeError means a message is over one of the platform's limits.
type TooLargeError struct {
	What      string
	Size, Max int
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("%s is over the platform's limit: %d of at most %d", e.What, e.Size, e.Max)
}

// Fit refuses a message over a limit. Platforms call it before every send and edit, so that nothing is cut without anyone knowing: whoever built the message shortens it, or falls back to Plain.
func Fit(l Limits, out Outgoing) error {
	if out.Empty() {
		return ErrEmpty
	}
	over := func(what string, size, most int) error {
		if most > 0 && size > most {
			return &TooLargeError{What: what, Size: size, Max: most}
		}
		return nil
	}
	runes := utf8.RuneCountInString
	if out.Text != "" {
		if strings.TrimSpace(Visible(out.Text, out.LinkBase)) == "" {
			return ErrEmpty
		}
		if err := over("text", l.TextSize(out.Text, out.LinkBase), l.Text); err != nil {
			return err
		}
	}
	if c := out.Card; c != nil {
		body := runes(Visible(c.Body, out.LinkBase))
		total := runes(c.Title) + body
		if c.Title == "" && body == 0 && len(c.Fields) == 0 && c.Table == nil {
			return ErrEmpty
		}
		if err := errors.Join(over("card title", runes(c.Title), l.Title), over("card body", body, l.Body), over("card fields", len(c.Fields), l.Fields)); err != nil {
			return err
		}
		for _, f := range c.Fields {
			if err := errors.Join(over("field label", runes(f.Label), l.FieldLabel), over("field value", runes(f.Value), l.FieldValue), checkURL(f.URL, true, 0)); err != nil {
				return err
			}
			total += runes(f.Label) + runes(f.Value)
		}
		if c.Table != nil {
			total += runes(c.Table.Text())
		}
		if err := errors.Join(over("card", total, l.Card), checkURL(c.URL, true, 0)); err != nil {
			return err
		}
	}
	links := out.Links()
	if err := over("buttons", len(links), l.Buttons); err != nil {
		return err
	}
	for _, b := range links {
		if err := fitButton(l, b); err != nil {
			return err
		}
	}
	if l.Check != nil {
		return l.Check(out)
	}
	return nil
}

func fitButton(l Limits, b Button) error {
	if strings.TrimSpace(b.Label) == "" {
		return errors.New("a button needs a label")
	}
	if n := utf8.RuneCountInString(b.Label); l.ButtonLabel > 0 && n > l.ButtonLabel {
		return &TooLargeError{What: "button label", Size: n, Max: l.ButtonLabel}
	}
	if (b.ID == "") == (b.URL == "") {
		return errors.New("a button has either an id or an address")
	}
	if b.URL != "" {
		return checkURL(b.URL, false, l.URL)
	}
	if !buttonIDPattern.MatchString(b.ID) {
		return errors.New("a button's id is letters, digits, dashes and underscores")
	}
	if n := len(ButtonData(b.ID)); l.ButtonBytes > 0 && n > l.ButtonBytes {
		return &TooLargeError{What: "button id", Size: n, Max: l.ButtonBytes}
	}
	return nil
}

// checkURL accepts web addresses only, and never repeats a refused one.
func checkURL(raw string, optional bool, most int) error {
	if raw == "" && optional {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("a link opens a web address only")
	}
	if n := utf8.RuneCountInString(raw); most > 0 && n > most {
		return &TooLargeError{What: "link", Size: n, Max: most}
	}
	return nil
}
