package discord

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// missedFor is how old a message sent while nothing listened may be and still be answered. Whoever sent an older one has moved on.
	missedFor = 10 * time.Minute
	// missedPage is the most messages Discord gives at once, and missedPages how many times one channel is read.
	missedPage  = 100
	missedPages = 5
	// missedReads is how many channels are read at a time, since live messages wait for all of them, and missedTries how often one is tried.
	missedReads = 8
	missedTries = 3
	// discordEpoch is the start of 2015 in milliseconds, which Discord's ids count from.
	discordEpoch = 1420070400000
)

// idAt is the lowest id a message sent at t can have.
func idAt(t time.Time) int64 { return (t.UnixMilli() - discordEpoch) << 22 }

// number is an id as a number, which grows with time. It is 0 for what is no id.
func number(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// place is a channel or a thread that is listened to.
type place struct {
	id string
	// parent is the channel a thread is in.
	parent string
	// last is the newest message in it, as Discord said when the session began.
	last string
}

// newSession finds where a session that is not a resumed one carries on from, since Discord sends such a session nothing from before it, and takes in the direct messages sent since. servers is how many it is to be told about next.
func (l *listener) newSession(ctx context.Context, servers int) {
	now := time.Now()
	at, err := l.cur.Load(ctx)
	if err == nil && at == 0 {
		// These tokens were never listened to, so nothing was missed.
		l.since, l.behind = idAt(now), 0
		l.reached(ctx, l.since)
		return
	}
	if err != nil {
		log.Warn().Err(err).Msg("Finding the last Discord message that was taken in failed")
	}
	l.since, l.behind = max(at, idAt(now.Add(-missedFor))), servers+1
	var ids []string
	if d, ok := l.h.(chat.DirectChannels); ok {
		if ids, err = d.DirectChannels(ctx); err != nil {
			log.Warn().Err(err).Msg("Finding the direct messages to read again failed")
		}
	}
	places := make([]place, len(ids))
	for i, id := range ids {
		places[i] = place{id: id}
	}
	l.catchUp(ctx, "", "", places)
}

// catchUp takes in what was written to the bot in one server, or in direct messages where guildID is empty, since the last message before this session. The handler leaves out what it already has.
func (l *listener) catchUp(ctx context.Context, guildID, roleID string, places []place) {
	type missed struct {
		message
		parent string
	}
	// A server in an outage can come back long after the session began.
	since := max(l.since, idAt(time.Now().Add(-missedFor)))
	places = slices.DeleteFunc(places, func(p place) bool { return guildID != "" && number(p.last) <= since })
	lists := make([][]message, len(places))
	rctx, cancel := context.WithTimeout(ctx, l.c.missedWait)
	defer cancel()
	var reads sync.WaitGroup
	free := make(chan struct{}, missedReads)
	for i, p := range places {
		free <- struct{}{}
		reads.Go(func() {
			defer func() { <-free }()
			defer fault.Caught(fault.About{"channel": p.id}, "Reading what was sent on Discord while nothing listened failed")
			lists[i] = l.sentSince(rctx, p.id, since)
		})
	}
	reads.Wait()
	var found []missed
	for i, p := range places {
		for _, m := range lists[i] {
			// Discord leaves the server out here, and a message without one would count as a direct message.
			m.GuildID, m.ChannelID = guildID, p.id
			if l.forBot(m, roleID) {
				found = append(found, missed{m, p.parent})
			}
		}
	}
	slices.SortFunc(found, func(a, b missed) int { return cmp.Compare(number(a.ID), number(b.ID)) })
	for _, m := range found {
		in := inThread(l.inbound(m.message, roleID), m.parent)
		l.deliver(ctx, m.ID, func() error { return l.h.Message(ctx, in) })
	}
	l.behind = max(0, l.behind-1)
	l.reached(ctx, l.newest)
}

// sentSince reads what was written in a channel after a message.
func (l *listener) sentSince(ctx context.Context, channelID string, after int64) []message {
	if !snowflakePattern.MatchString(channelID) {
		return nil
	}
	var all []message
	for range missedPages {
		q := url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(missedPage)}}
		page, err := l.page(ctx, "/channels/"+channelID+"/messages?"+q.Encode())
		if err != nil {
			// The bot does not hear what is written where it may not look, so a refusal is nothing to tell of
			if !turnedDown(err) && !errors.Is(ctx.Err(), context.Canceled) {
				log.Warn().Err(err).Str("channel", channelID).Msg("Reading what was sent on Discord while nothing listened failed")
			}
			return all
		}
		all = append(all, page...)
		for _, m := range page {
			after = max(after, number(m.ID))
		}
		if len(page) < missedPage {
			break
		}
	}
	return all
}

// page reads messages, and tries again when Discord is at fault.
func (l *listener) page(ctx context.Context, path string) (page []message, err error) {
	for try := range missedTries {
		if try > 0 && l.c.sleep(ctx, time.Second<<try) != nil {
			return nil, err
		}
		err = chat.Retry(ctx, 20*time.Second, func(ctx context.Context) error {
			return l.c.call(ctx, http.MethodGet, path, l.creds.BotToken, nil, &page)
		})
		if err == nil || turnedDown(err) {
			break
		}
	}
	return page, err
}

// turnedDown reports whether Discord said no, rather than failed.
func turnedDown(err error) bool {
	var r *refusal
	return errors.As(err, &r) && r.api.Status < http.StatusInternalServerError
}

// reached keeps the newest message that was taken in, for the next session to carry on from. It waits while an older one may still be read: a session that ends before then has the next read all of it again, and the handler leaves out what it has.
func (l *listener) reached(ctx context.Context, id int64) {
	l.newest = max(l.newest, id)
	if l.behind > 0 || l.newest <= l.at {
		return
	}
	if err := l.cur.Save(ctx, l.newest); err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("Keeping the last Discord message that was taken in failed")
		}
		return
	}
	l.at = l.newest
}
