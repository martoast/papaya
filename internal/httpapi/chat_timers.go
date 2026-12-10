package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor's timers (remind_me; Alex, 2026-12-10: nothing woke anyone
// at the time something was due). A timer is stored (it survives a hub
// restart) and the watcher's pass fires it: the owner's Conductor gets a
// message from Papaya's watcher with the text, or, with no Conductor, the
// person's phone gets it.

// Limits.
const (
	maxTimers     = 50
	maxTimerAhead = 30 * 24 * time.Hour
	maxTimerRunes = 500
)

// RemindMe is the Conductor's remind_me: in minutes from now, or at a time
// ("HH:MM" in the person's zone, the next one to come, or RFC 3339).
func (b peerBackend) RemindMe(ctx context.Context, me agent.Thread, inMinutes int, at, text string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", errors.New("say what to remind you of (text)")
	case len([]rune(text)) > maxTimerRunes:
		return "", fmt.Errorf("the text is over %d characters", maxTimerRunes)
	case (inMinutes > 0) == (strings.TrimSpace(at) != ""):
		return "", errors.New("give either in_minutes or at, not both")
	}
	c := b.s.chat
	now := c.now()
	loc := c.zoneOf(ctx, me.Owner)
	var when time.Time
	if inMinutes > 0 {
		when = now.Add(time.Duration(inMinutes) * time.Minute)
	} else {
		w, err := parseTimerAt(strings.TrimSpace(at), now, loc)
		if err != nil {
			return "", err
		}
		when = w
	}
	if !when.After(now) {
		return "", errors.New("that time has passed")
	}
	if when.Sub(now) > maxTimerAhead {
		return "", errors.New("at most 30 days ahead")
	}
	pending, err := c.opts.Store.ListConductorTimers(ctx, me.Owner)
	if err != nil {
		return "", errors.New("could not read your reminders; retry")
	}
	if len(pending) >= maxTimers {
		return "", fmt.Errorf("you already have %d reminders; cancel some first", maxTimers)
	}
	id, err := c.opts.Store.AddConductorTimer(ctx, store.ConductorTimer{Owner: me.Owner, At: when.UnixMilli(), Text: text, CreatedAt: now.UnixMilli()})
	if err != nil {
		return "", errors.New("could not keep the reminder; retry")
	}
	return fmt.Sprintf("reminder %d set for %s; you get a message from Papaya's watcher then", id, when.In(loc).Format("Mon 15:04")), nil
}

// parseTimerAt reads "HH:MM" (the next such time in loc) or RFC 3339.
func parseTimerAt(at string, now time.Time, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		return t, nil
	}
	h, m, ok := strings.Cut(at, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return time.Time{}, errors.New(`at is "HH:MM" (your time) or a full date like 2026-12-10T12:45:00-08:00`)
	}
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), hh, mm, 0, 0, loc)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t, nil
}

// ListReminders is the Conductor's list_reminders.
func (b peerBackend) ListReminders(ctx context.Context, me agent.Thread) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	return b.s.chat.remindersText(ctx, me.Owner), nil
}

// remindersText lists owner's reminders, one a line ("" when none).
func (c *Chat) remindersText(ctx context.Context, owner string) string {
	ts, err := c.opts.Store.ListConductorTimers(ctx, owner)
	if err != nil {
		return "could not read your reminders"
	}
	if len(ts) == 0 {
		return "no reminders set"
	}
	loc := c.zoneOf(ctx, owner)
	var sb strings.Builder
	sb.WriteString("Your reminders:")
	for _, t := range ts {
		fmt.Fprintf(&sb, "\n- %d at %s: %s", t.ID, time.UnixMilli(t.At).In(loc).Format("Mon 15:04"), oneLine(t.Text, 160))
	}
	return sb.String()
}

// CancelReminder is the Conductor's cancel_reminder.
func (b peerBackend) CancelReminder(ctx context.Context, me agent.Thread, id int64) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	ok, err := b.s.chat.opts.Store.CancelConductorTimer(ctx, me.Owner, id)
	switch {
	case err != nil:
		return "", errors.New("could not cancel it; retry")
	case !ok:
		return "", fmt.Errorf("no reminder %d of yours is waiting", id)
	}
	return fmt.Sprintf("reminder %d cancelled", id), nil
}

// timerLease is how long a claim holds before a timer whose delivery never
// completed (a crash, a failed send) is due again (Sol,
// conductor-plus-fce0d00 1): at least once, never silently lost.
const timerLease = 2 * time.Minute

// fireTimers delivers every timer that is due: each is claimed first (so
// overlapping passes do not both send it), delivered, then recorded as
// delivered; a delivery that fails leaves the claim to go stale, and the
// timer is tried again.
func (c *Chat) fireTimers(ctx context.Context, s *Server, now time.Time) {
	stale := now.Add(-timerLease).UnixMilli()
	due, err := c.opts.Store.DueConductorTimers(ctx, now.UnixMilli(), stale)
	if err != nil {
		log.Printf("chat: timers: %v", err)
		return
	}
	for _, t := range due {
		if ok, err := c.opts.Store.ClaimConductorTimer(ctx, t.ID, now.UnixMilli(), stale); err != nil || !ok {
			continue
		}
		if _, err := (peerBackend{s: s}).scopeOfOwner(t.Owner); err != nil {
			// Its owner is no longer on the team: nothing is sent to them,
			// not even to a phone they left subscribed (finding 2).
			log.Printf("chat: timers: reminder %d dropped: its owner is not on the team", t.ID)
			_ = c.opts.Store.DeliveredConductorTimer(ctx, t.ID, now.UnixMilli())
			continue
		}
		if !c.deliverTimer(ctx, s, t, now) {
			continue // the claim goes stale: it is tried again
		}
		if err := c.opts.Store.DeliveredConductorTimer(ctx, t.ID, now.UnixMilli()); err != nil {
			log.Printf("chat: timers: reminder %d sent but not recorded: %v", t.ID, err)
		}
	}
}

// deliverTimer sends timer t to its owner's Conductor, or their phone; true
// when it reached one of them.
func (c *Chat) deliverTimer(ctx context.Context, s *Server, t store.ConductorTimer, now time.Time) bool {
	// The same words on every try, so a retry under the same client id is
	// answered from the first one's receipt (Sol, conductor-plus-7884b82 1):
	// nothing here depends on when it is tried, the zone aside.
	loc := c.zoneOf(ctx, t.Owner)
	at := time.UnixMilli(t.At)
	text := fmt.Sprintf("Reminder you set for %s: %s", at.In(loc).Format("Mon 15:04"), t.Text)
	if condID, _ := s.conductorOf(ctx, t.Owner); condID != "" {
		// One client id per timer: a retry after a delivery that went out
		// but was not recorded is answered from the first one's receipt,
		// not queued again (Sol, conductor-plus-882fdcf 2).
		if err := c.sendAsWatcherID(ctx, s, t.Owner, condID, text+"\nAct on it now (it is what you asked to be reminded of).", "timer-"+strconv.FormatInt(t.ID, 10)); err == nil {
			c.recordActivity(ctx, t.Owner, Activity{Kind: activityNoticed, Text: "reminder: " + oneLine(t.Text, 200)})
			return true
		}
	}
	if _, err := (peerBackend{s: s}).scopeOfOwner(t.Owner); err != nil {
		return false // left the team meanwhile: nothing to their phone
	}
	if c.pushPerson(ctx, t.Owner, pushNote{Title: "Reminder", Body: oneLine(t.Text, 200), Tag: "timer:" + strconv.FormatInt(t.ID, 10)}) > 0 {
		c.recordActivity(ctx, t.Owner, Activity{Kind: activityPinged, Text: "reminder: " + oneLine(t.Text, 200)})
		return true
	}
	return false
}
