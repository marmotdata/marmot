package guru

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// One trigger polls Guru's list of unverified cards: card_needs_verification reports each card of a watched collection once when it comes to need verification, because its verification lapsed, someone edited it or a verifier was asked. It reads the list's verification fields only, never card text, comments or people. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerNeedsVerification = "card_needs_verification"
	defaultWatchMinutes      = 15
	maxWatchMinutes          = 1440
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerNeedsVerification, Version: 1, Title: "Card needs verification",
		Description: "Fires once when a card in a watched collection comes to need verification after the watch starts, because its verification lapsed, it was edited or a verifier was asked. Polls Guru's unverified cards every interval_minutes. The card's title is in the event's untrusted detail.",
		Targets:     []pluginsdk.TargetKind{kindCard},
		Params: []pluginsdk.ToolParam{
			{Name: "collections", Description: "IDs of the collections to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 64, Pattern: idChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 15", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
		Conditions: []string{"update", "new_verifier", "question", "requested", "expired", "automation", "other"},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerNeedsVerification {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	collections, _ := params["collections"].([]string)
	if len(collections) == 0 {
		return status.Error(codes.InvalidArgument, "card_needs_verification needs at least one collection")
	}
	for _, id := range collections {
		if !idPattern.MatchString(id) {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a collection ID", id))
		}
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{client: s.client(ctx, config, "marmot-plugin-guru/triggers"), includeLimited: config.IncludeLimited, collections: collections, emit: emit}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := sleepCtx(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

// watchedCard is what the trigger reads of an unverified card: its verification fields, never its content or people.
type watchedCard struct {
	ID                 string         `json:"id"`
	Title              string         `json:"preferredPhrase"`
	Slug               string         `json:"slug"`
	Collection         *collectionRef `json:"collection"`
	VerificationState  string         `json:"verificationState"`
	VerificationReason string         `json:"verificationReason"`
	LastVerified       string         `json:"lastVerified"`
	InitiatedAt        string         `json:"verificationInitiationDate"`
	Archived           bool           `json:"archived"`
	ShareStatus        string         `json:"shareStatus"`
}

// key names one lapse of one card: a card verified and then due again is a new lapse.
func (c *watchedCard) key() string {
	return c.ID + "|" + c.LastVerified + "|" + c.InitiatedAt
}

type watch struct {
	client         *client
	includeLimited bool
	collections    []string
	// seen holds the lapses at the last poll; nil until the first poll, which only records them.
	seen map[string]bool
	emit func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// poll reads the unverified cards and fires once for each lapse it has not seen. A failed read is logged and tried again at the next poll, except when Guru refuses the token, which polling again will not fix.
func (w *watch) poll(ctx context.Context) error {
	cards, err := list[watchedCard](ctx, w.client, "/cards/verificationmgr", nil)
	if err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Msg("Could not read the unverified cards; trying again at the next poll")
		return ctx.Err()
	}
	// Who may see the watched collections is read again in each poll.
	l := &limits{client: w.client, off: w.includeLimited}
	open := map[string]bool{}
	for _, id := range w.collections {
		hidden, err := l.limited(ctx, id)
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not read who may see the watched collections; trying again at the next poll")
			return ctx.Err()
		}
		open[id] = !hidden
	}
	now := map[string]bool{}
	var fresh []*watchedCard
	for i := range cards {
		c := &cards[i]
		if c.Archived || !sharedStatus(c.ShareStatus) || !idPattern.MatchString(c.ID) || c.Collection == nil || !open[c.Collection.ID] || c.VerificationState == "TRUSTED" {
			continue
		}
		k := c.key()
		now[k] = true
		if w.seen != nil && !w.seen[k] {
			fresh = append(fresh, c)
		}
	}
	first := w.seen == nil
	w.seen = now
	if first {
		return ctx.Err()
	}
	for _, c := range fresh {
		if err := w.fire(c); err != nil {
			return err
		}
	}
	return ctx.Err()
}

var conditions = map[string]bool{"update": true, "new_verifier": true, "question": true, "requested": true, "expired": true, "automation": true}

func (w *watch) fire(c *watchedCard) error {
	condition := strings.ToLower(c.VerificationReason)
	if !conditions[condition] {
		condition = "other"
	}
	facts := map[string]any{
		"card_id":            c.ID,
		"collection_id":      capFact(c.Collection.ID),
		"condition":          condition,
		"verification_state": capFact(strings.ToLower(c.VerificationState)),
	}
	if c.LastVerified != "" {
		facts["last_verified"] = capFact(c.LastVerified)
	}
	if link := appURL("card", c.Slug); link != "" {
		facts["url"] = capFact(link)
	}
	if err := w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerNeedsVerification,
		Target:      pluginsdk.TriggerTarget{Kind: kindCard, Namespace: c.Collection.ID, Name: c.ID},
		Facts:       facts,
		ObservedAt:  time.Now(),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerNeedsVerification, c.key()),
		// The title is written by people in Guru, so it travels only in the untrusted detail.
		Detail: titleOr(c.Title),
	}); err != nil {
		return fmt.Errorf("emitting a card_needs_verification event: %w", err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
