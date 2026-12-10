package httpapi

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	// The hub runs on a minimal image with no zone files: the zones the
	// morning brief reads come with the binary.
	_ "time/tzdata"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The morning brief (Alex, 2026-12-09): once a day, at ChatOptions.BriefAt
// in the person's own time zone, the person hears what happened while they
// were away. With a Conductor, the watcher asks it to write the brief from
// its activity since the last one and send it with notify_person; with
// none, the hub pushes a plain summary of the activity itself. When the
// last brief went out is kept in the store, so a restart does not send
// a second one the same morning.

const (
	// briefWindow is how late a brief may still go out: a hub that was down
	// at the hour sends it when it is back, but not in the evening.
	briefWindow = 3 * time.Hour
	// briefFirstLook is how far back the first brief of a person looks.
	briefFirstLook = 24 * time.Hour
	// briefLines and briefChars cap the activity put in the Conductor's
	// message.
	briefLines = 60
	briefChars = 6000
)

// parseBriefAt reads "HH:MM"; ok is false for "off" or anything else.
func parseBriefAt(s string) (hour, minute int, ok bool) {
	h, m, found := strings.Cut(strings.TrimSpace(s), ":")
	if !found {
		return 0, 0, false
	}
	hour, err1 := strconv.Atoi(h)
	minute, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, false
	}
	return hour, minute, true
}

// runBrief looks on each tick whose morning brief is due, until the Chat
// closes.
func (c *Chat) runBrief(s *Server) {
	defer c.bg.Done()
	t := c.opts.NewBriefTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C():
			c.briefPass(c.ctx, s)
		}
	}
}

// briefPass sends every person whose hour has come their brief.
func (c *Chat) briefPass(ctx context.Context, s *Server) {
	hour, minute, ok := parseBriefAt(c.opts.BriefAt)
	if !ok || s == nil {
		return
	}
	ts, err := c.opts.Store.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		log.Printf("chat: morning brief: list chats: %v", err)
		return
	}
	owners := map[string]bool{}
	for _, t := range ts {
		if t.Owner != "" && t.ArchivedAt == 0 && t.DeletingAt == 0 {
			owners[t.Owner] = true
		}
	}
	now := c.now()
	for _, owner := range sortedSet(owners) {
		if _, err := (peerBackend{s: s}).scopeOfOwner(owner); err != nil {
			continue // no longer on the team
		}
		loc := c.zoneOf(ctx, owner)
		local := now.In(loc)
		due := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
		if now.Before(due) || now.Sub(due) > briefWindow {
			continue
		}
		last, err := c.opts.Store.GetBriefAt(ctx, owner)
		if err != nil {
			log.Printf("chat: morning brief of %s: %v", owner, err)
			continue
		}
		if last >= due.UnixMilli() {
			continue // sent this morning already
		}
		// Recorded before it is sent: a crash in between loses one brief
		// rather than sending two.
		if err := c.opts.Store.PutBriefAt(ctx, owner, now.UnixMilli()); err != nil {
			log.Printf("chat: morning brief of %s not recorded, not sent: %v", owner, err)
			continue
		}
		since := last
		if since == 0 {
			since = now.Add(-briefFirstLook).UnixMilli()
		}
		c.sendBrief(ctx, s, owner, since, now, loc)
	}
}

// zoneOf is owner's time zone: the one their newest browser with
// notifications on sent, else the hub's own.
func (c *Chat) zoneOf(ctx context.Context, owner string) *time.Location {
	subs, err := c.opts.Store.ListPushSubscriptions(ctx, owner)
	if err == nil {
		for i := len(subs) - 1; i >= 0; i-- {
			if subs[i].TZ == "" {
				continue
			}
			if loc, err := time.LoadLocation(subs[i].TZ); err == nil {
				return loc
			}
		}
	}
	return c.loc()
}

// sendBrief sends owner's brief covering the activity after since.
func (c *Chat) sendBrief(ctx context.Context, s *Server, owner string, since int64, now time.Time, loc *time.Location) {
	acts, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: owner, SinceAt: since, Limit: briefLines})
	if err != nil {
		log.Printf("chat: morning brief of %s: activity: %v", owner, err)
		return
	}
	// Oldest first, the way a brief tells it.
	for i, j := 0, len(acts)-1; i < j; i, j = i+1, j-1 {
		acts[i], acts[j] = acts[j], acts[i]
	}
	if condID, _ := s.conductorOf(ctx, owner); condID != "" {
		req := briefRequest(acts, since, now, loc)
		if now.In(loc).Weekday() == time.Monday {
			// Monday's brief carries the week's scorecard (chat_scorecard.go).
			if this, last, err := c.weekScores(ctx, owner, now); err == nil {
				req += "\n\nIt is Monday: include this week's scorecard in one or two lines (what improved, what did not):\n" + scorecardText(this, last)
			}
		}
		err := c.sendAsWatcher(ctx, s, owner, condID, req)
		if err == nil {
			return
		}
		log.Printf("chat: morning brief: could not reach the Conductor of %s: %v", owner, err)
	}
	var waiting []string
	if snap, err := c.conductorSnapshot(ctx, owner); err == nil {
		for _, ch := range snap.Chats {
			if ch.State == "needs-you" {
				waiting = append(waiting, ch.Name)
			}
		}
	}
	if len(acts) == 0 && len(waiting) == 0 {
		return // nothing happened and nothing waits: no reason to buzz a phone
	}
	body := briefSummary(acts, waiting)
	c.pushPerson(ctx, owner, pushNote{Title: "Morning brief", Body: body, Tag: "brief"})
	c.recordActivity(ctx, owner, Activity{Kind: activityPinged, Text: briefFallbackPrefix + body})
}

// The activity lines a brief is recorded as: the Conductor's own
// (notify_person with brief) and the hub's summary when there is no
// Conductor to write it (Home shows which is which).
const (
	briefConductorPrefix = "brief: "
	briefFallbackPrefix  = "morning brief: "
)

// sendAsWatcher sends threadID a message from Papaya's watcher (never the
// person's), built like wakeConductor's: it joins a running turn or starts
// one.
func (c *Chat) sendAsWatcher(ctx context.Context, s *Server, owner, threadID, text string) error {
	return c.sendAsWatcherID(ctx, s, owner, threadID, text, clientID())
}

// sendAsWatcherID is sendAsWatcher with the client id given: the same id
// again is answered from the first send's receipt (sent once).
func (c *Chat) sendAsWatcherID(ctx context.Context, s *Server, owner, threadID, text, cid string) error {
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(owner)
	if err != nil {
		return err
	}
	caller := agent.Caller{Login: owner, Admin: !sc.member, AgentOf: watcherID, AgentName: watcherName,
		AgentMode: agent.ModeAuto, Policy: sc.policy}
	ack := c.opts.Manager.Do(ctx, caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: cid, ThreadID: threadID, Text: text, Mode: agent.SendSteer,
	})
	if !ack.OK {
		return fmt.Errorf("%s", cmpOr(ack.Error, "the message was not accepted"))
	}
	return nil
}

// briefRequest is the Conductor's message asking for the brief.
func briefRequest(acts []store.ConductorActivity, since int64, now time.Time, loc *time.Location) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Papaya's watcher: it is %s for the person, time for their morning brief. ", now.In(loc).Format("15:04"))
	fmt.Fprintf(&sb, "Your activity since the last brief (%s):\n", time.UnixMilli(since).In(loc).Format("Mon 15:04"))
	if len(acts) == 0 {
		sb.WriteString("(nothing recorded)\n")
	}
	used := 0
	for i, a := range acts {
		line := fmt.Sprintf("- %s %s: %s\n", time.UnixMilli(a.At).In(loc).Format("15:04"), a.Kind, a.Text)
		if used+len(line) > briefChars {
			fmt.Fprintf(&sb, "- ... and %d more\n", len(acts)-i)
			break
		}
		used += len(line)
		sb.WriteString(line)
	}
	sb.WriteString("Check the overview for what still waits on the person. Then write a short overnight brief: what you noticed, " +
		"what you fixed, and what is still waiting on them, and send it with notify_person (brief: true) as one message of at most 200 characters. " +
		"If nothing happened and nothing waits, send one short line saying so.")
	return sb.String()
}

// briefSummary is the brief a person with no Conductor gets: counts, what
// was noticed, and what waits on them.
func briefSummary(acts []store.ConductorActivity, waiting []string) string {
	var noticed []string
	for _, a := range acts {
		if a.Kind == activityNoticed {
			noticed = append(noticed, a.Text)
		}
	}
	var parts []string
	if len(noticed) > 0 {
		n := len(noticed)
		shown := noticed[max(0, n-3):]
		s := fmt.Sprintf("Overnight Papaya noticed %d thing(s): %s", n, strings.Join(shown, "; "))
		if n > len(shown) {
			s += "; …"
		}
		parts = append(parts, s+".")
	} else if len(acts) > 0 {
		parts = append(parts, fmt.Sprintf("Overnight: %d update(s).", len(acts)))
	}
	if len(waiting) > 0 {
		parts = append(parts, "Waiting on you: "+strings.Join(waiting, ", ")+".")
	}
	return strings.Join(parts, " ")
}
