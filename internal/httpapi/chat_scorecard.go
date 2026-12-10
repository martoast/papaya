package httpapi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor's learning loop, the part that needs no memory store (Alex,
// 2026-12-10: it must measurably get better week over week). A correction
// from the person is logged (log_correction) and becomes a standing rule; one
// that repeats a rule it already had is flagged as a repeated mistake. The
// hub computes a weekly scorecard from records it keeps itself (the activity
// feed), so it is not the Conductor grading itself: corrections and repeated
// mistakes (should fall), what it decided alone against what it asked the
// person (should rise), how long a stuck chat waited for its first action,
// and goals met. Monday's brief carries it; the Conductor's scorecard tool
// shows it any time.

// More activity kinds (chat_activity.go has noticed, acted, pinged).
const (
	activityCorrected = "corrected" // the person corrected the Conductor
	activityRepeat    = "repeat"    // ...on something a standing rule already said
	activityAsked     = "asked"     // the Conductor put a decision to the person
	activityGoalMet   = "goal-met"  // a goal was marked met
)

// LogCorrection is the Conductor's log_correction: what the person
// corrected, and the rule it learned (added to its standing instructions
// unless it already had it, which marks a repeated mistake).
func (b peerBackend) LogCorrection(ctx context.Context, me agent.Thread, what, rule string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	what, rule = oneLine(what, 300), oneLine(rule, 300)
	if what == "" {
		return "", errors.New("say what the person corrected (what)")
	}
	c := b.s.chat
	kind := activityCorrected
	answer := "correction logged"
	if rule != "" {
		c.ledgerMu.Lock()
		l, err := c.ledger(ctx, me.Owner)
		if err != nil {
			c.ledgerMu.Unlock()
			return "", err
		}
		if had := sameRule(l.Standing, rule); had != "" {
			kind = activityRepeat
			answer = fmt.Sprintf("correction logged as a REPEATED mistake: your standing rule already said %q. Follow it; if it was unclear, rewrite it with ledger_set", had)
		} else {
			l.Standing = append(l.Standing, rule+" ("+c.now().In(c.zoneOf(ctx, me.Owner)).Format("2006-01-02")+", the person's correction)")
			body, err := l.Encode()
			if err == nil {
				err = c.opts.Store.PutLedger(ctx, me.Owner, body, c.now().UnixMilli())
			}
			if err != nil {
				c.ledgerMu.Unlock()
				return "", fmt.Errorf("could not keep the rule: %v", err)
			}
			answer = "correction logged, and the rule is now one of your standing instructions"
		}
		c.ledgerMu.Unlock()
	}
	c.recordActivity(ctx, me.Owner, Activity{Kind: kind, Text: "corrected: " + what})
	return answer, nil
}

// sameRule is the standing rule that already says rule, or "".
func sameRule(standing []string, rule string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		if i := strings.LastIndex(s, " ("); i > 0 && strings.HasSuffix(s, ")") {
			s = s[:i] // the date and source a learned rule carries
		}
		return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}), " ")
	}
	want := norm(rule)
	if want == "" {
		return ""
	}
	for _, s := range standing {
		if have := norm(s); have != "" && (have == want || strings.Contains(have, want) || strings.Contains(want, have)) {
			return s
		}
	}
	return ""
}

// scorecard is one week's measures.
type scorecard struct {
	Corrections, Repeats int
	DecidedAlone, Asked  int
	Unblocked            int
	UnblockMedian        time.Duration
	GoalsMet             int
}

// scoreOf computes a scorecard from activity lines (any order).
func scoreOf(acts []store.ConductorActivity) scorecard {
	var sc scorecard
	sorted := append([]store.ConductorActivity(nil), acts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].At < sorted[j].At })
	waitingSince := map[string]int64{} // chat -> when the watcher noticed it, until the Conductor acted on it
	var waits []time.Duration
	for _, a := range sorted {
		switch a.Kind {
		case activityCorrected:
			sc.Corrections++
		case activityRepeat:
			sc.Corrections++
			sc.Repeats++
		case activityAsked, activityPinged:
			sc.Asked++
		case activityGoalMet:
			sc.GoalsMet++
		case activityNoticed:
			if a.ChatID != "" {
				if _, ok := waitingSince[a.ChatID]; !ok {
					waitingSince[a.ChatID] = a.At
				}
			}
		case activityActed:
			if strings.HasPrefix(a.Text, "answered ") {
				sc.DecidedAlone++
			}
			if since, ok := waitingSince[a.ChatID]; ok && a.ChatID != "" {
				waits = append(waits, time.Duration(a.At-since)*time.Millisecond)
				delete(waitingSince, a.ChatID)
			}
		}
	}
	sc.Unblocked = len(waits)
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		sc.UnblockMedian = waits[len(waits)/2]
	}
	return sc
}

// weekScores is owner's scorecard for the 7 days before now and the 7
// before those.
func (c *Chat) weekScores(ctx context.Context, owner string, now time.Time) (this, last scorecard, err error) {
	from := now.Add(-14 * 24 * time.Hour).UnixMilli()
	acts, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: owner, SinceAt: from, Limit: store.ConductorActivityKeep})
	if err != nil {
		return scorecard{}, scorecard{}, err
	}
	split := now.Add(-7 * 24 * time.Hour).UnixMilli()
	var a, b []store.ConductorActivity
	for _, x := range acts {
		if x.At >= split {
			a = append(a, x)
		} else {
			b = append(b, x)
		}
	}
	return scoreOf(a), scoreOf(b), nil
}

// scorecardText says the week against the one before, with which way each
// measure should go.
func scorecardText(this, last scorecard) string {
	line := func(name string, now, before int, better string) string {
		trend := "same as last week"
		switch {
		case now > before:
			trend = fmt.Sprintf("up from %d", before)
		case now < before:
			trend = fmt.Sprintf("down from %d", before)
		}
		return fmt.Sprintf("- %s: %d (%s; should go %s)", name, now, trend, better)
	}
	var sb strings.Builder
	sb.WriteString("Conductor scorecard, last 7 days (from Papaya's own records):\n")
	sb.WriteString(line("Corrections from the person", this.Corrections, last.Corrections, "down") + "\n")
	sb.WriteString(line("Repeated mistakes (a correction a standing rule already covered)", this.Repeats, last.Repeats, "to zero") + "\n")
	sb.WriteString(line("Questions decided alone", this.DecidedAlone, last.DecidedAlone, "up") + "\n")
	sb.WriteString(line("Times the person was asked or pinged", this.Asked, last.Asked, "down") + "\n")
	unblock := "no stuck chat was acted on"
	if this.Unblocked > 0 {
		unblock = fmt.Sprintf("%d stuck chat(s) acted on, median %s from noticed to first action", this.Unblocked, roundDur(this.UnblockMedian))
		if last.Unblocked > 0 {
			unblock += fmt.Sprintf(" (last week %s)", roundDur(last.UnblockMedian))
		}
	}
	sb.WriteString("- Unblocking: " + unblock + " (should get faster)\n")
	sb.WriteString(line("Goals met", this.GoalsMet, last.GoalsMet, "up"))
	return sb.String()
}

// Scorecard is the Conductor's scorecard tool.
func (b peerBackend) Scorecard(ctx context.Context, me agent.Thread) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return "", err
	}
	this, last, err := b.s.chat.weekScores(ctx, me.Owner, b.s.chat.now())
	if err != nil {
		return "", errors.New("could not read the activity; retry")
	}
	return scorecardText(this, last), nil
}
