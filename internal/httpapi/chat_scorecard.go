package httpapi

import (
	"context"
	"encoding/json"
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
	activityCorrected = "corrected" // the person corrected the Conductor (from a turn they started)
	activityRepeat    = "repeat"    // ...on something a standing rule already said
	activityAsked     = "asked"     // the Conductor put a decision to the person
	activityGoalMet   = "goal-met"  // the Conductor marked a goal met (once per chat and revision)
	activityDecided   = "decided"   // a question card the Conductor answered for the person, accepted
)

// LogCorrection is the Conductor's log_correction (Sol, learning-1286652 1).
// Its source is the person's own message of a turn they started that only
// they wrote into (held as theirs for the whole call: no agent's steer, not
// a message Papaya composed); each source counts once, ever (a unique key).
// Under the gate, with the policy unchanged, the score event and the rule
// it proposes are kept in one transaction or not at all. The rule goes in
// the ledger's proposals, apart from the standing instructions, until the
// person confirms it. The count is the Conductor's report, labelled so.
func (b peerBackend) LogCorrection(ctx context.Context, me agent.Thread, what, rule string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	what, rule = oneLine(what, 300), oneLine(rule, 300)
	if what == "" {
		return "", errors.New("say what the person corrected (what)")
	}
	c := b.s.chat
	release, _, ok := b.holdPersonTurnMode(ctx, me)
	if !ok {
		return "", errors.New("a correction comes from the person: log it in a turn they started, before any agent's message joins it")
	}
	defer release()
	run, err := c.opts.Store.GetRun(ctx, me.ActiveRunID)
	if err != nil {
		return "", errors.New("could not read this turn; retry")
	}
	it, err := c.opts.Store.GetItem(ctx, run.UserItemID)
	if err != nil {
		return "", errors.New("could not read the person's message; retry")
	}
	var um agent.UserMessage
	if json.Unmarshal(it.Payload, &um) != nil || um.Sender.Kind != agent.OriginHuman || um.Sender.Login != me.Owner || um.Sender.Composed {
		return "", errors.New("this turn's message is not the person's own words")
	}
	c.ledgerMu.Lock()
	defer c.ledgerMu.Unlock()
	c.readGate(me.Owner)
	defer c.gate.RUnlock()
	if v, err := c.opts.Store.PolicyVersion(ctx); err != nil || v != sc.policy {
		return "", errors.New("access changed meanwhile; retry")
	}
	if src, err := c.opts.Store.GetThread(ctx, me.ID); err != nil || !src.Conductor || src.Owner != me.Owner || src.DeletingAt != 0 || !b.s.chatSees(sc, src) {
		return "", errNotConductor
	}
	l, err := c.ledger(ctx, me.Owner)
	if err != nil {
		return "", err
	}
	repeat, had, body := false, "", ""
	proposed := ""
	if rule != "" {
		if had = sameRule(l.Standing, rule); had != "" {
			repeat = true
		} else if proposed = sameRule(l.Proposals, rule); proposed != "" {
			// Said again, but only ever as the Conductor's proposal: not a
			// repeated mistake against a confirmed rule.
		} else {
			l.Proposals = append(l.Proposals, rule+" ("+c.now().In(c.zoneOf(ctx, me.Owner)).Format("2006-01-02")+learnedSuffix)
			if body, err = l.Encode(); err != nil {
				return "", fmt.Errorf("the rule cannot be kept: %v", err)
			}
		}
	}
	fresh, err := c.opts.Store.RecordCorrection(ctx, me.Owner, run.UserItemID, repeat, body, c.now().UnixMilli())
	switch {
	case err != nil:
		return "", errors.New("could not log the correction; nothing was kept; retry")
	case !fresh:
		return "this correction (the person's message of this turn) is already logged", nil
	}
	kind := activityCorrected
	if repeat {
		kind = activityRepeat
	}
	c.recordActivity(ctx, me.Owner, Activity{Kind: kind, Text: "corrected (as the Conductor reported it): " + what})
	switch {
	case rule == "":
		return "correction logged", nil
	case repeat:
		return fmt.Sprintf("correction logged as a REPEATED mistake: their standing instruction already says %q. Follow it; if it was unclear, ask them to restate it", had), nil
	case proposed != "":
		return fmt.Sprintf("correction logged; you had already proposed %q, still awaiting their confirmation: ask them to confirm it, and move it into standing only if they do", proposed), nil
	}
	return "correction logged; the rule is kept as your proposal (not one of the person's instructions until they confirm it)", nil
}

// learnedSuffix marks a rule the Conductor took from the person's
// correction: proposed by it, not confirmed by them.
const learnedSuffix = ", proposed by the Conductor from your correction)"

// sameRule is the rule that says exactly rule (compared without case,
// punctuation and the note a learned rule carries), or "".
func sameRule(rules []string, rule string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		if i := strings.LastIndex(s, " ("); i > 0 && strings.HasSuffix(s, strings.ToLower(learnedSuffix)) {
			s = s[:i]
		}
		return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}), " ")
	}
	want := norm(rule)
	if want == "" {
		return ""
	}
	for _, s := range rules {
		if norm(s) == want {
			return s
		}
	}
	return ""
}

// scorecard is one week's measures.
type scorecard struct {
	Corrections, Repeats int // as the Conductor reported them (log_correction)
	DecidedAlone         int // question cards it answered for the person, accepted
	Asked, Pinged        int // decisions put to the person; notifications sent
	GoalsMet             int // goals marked met, once per chat and revision
	// Responded is how many flagged chats got a next action from the
	// Conductor, ResponseMedian the median time to it; Partial: the routine
	// records do not reach back over the whole week.
	Responded      int
	ResponseMedian time.Duration
	Partial        bool
}

// responseOf measures, from routine activity lines (any order), the time
// from a chat flagged to the Conductor's next action on it.
func responseOf(acts []store.ConductorActivity) (int, time.Duration) {
	sorted := append([]store.ConductorActivity(nil), acts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].At < sorted[j].At })
	flaggedSince := map[string]int64{}
	var waits []time.Duration
	for _, a := range sorted {
		switch a.Kind {
		case activityNoticed:
			if _, ok := flaggedSince[a.ChatID]; !ok && a.ChatID != "" {
				flaggedSince[a.ChatID] = a.At
			}
		case activityActed:
			if since, ok := flaggedSince[a.ChatID]; ok && a.ChatID != "" {
				waits = append(waits, time.Duration(a.At-since)*time.Millisecond)
				delete(flaggedSince, a.ChatID)
			}
		}
	}
	if len(waits) == 0 {
		return 0, 0
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	return len(waits), waits[len(waits)/2]
}

// weekScores is owner's scorecard for the 7 days before now and the 7
// before those (Sol, learning-1286652 2): the counts are SQL totals over
// the score table (each event once, ever); the response measure reads the
// routine feed, whose coverage is its oldest line, so a week it does not
// reach back over is marked partial.
func (c *Chat) weekScores(ctx context.Context, owner string, now time.Time) (this, last scorecard, err error) {
	weekStart := now.Add(-7 * 24 * time.Hour)
	prevStart := now.Add(-14 * 24 * time.Hour)
	fill := func(sc *scorecard, from, to time.Time) error {
		n, err := c.opts.Store.CountScores(ctx, owner, from.UnixMilli(), to.UnixMilli())
		if err != nil {
			return err
		}
		sc.Corrections, sc.Repeats, sc.DecidedAlone = n["correction"], n["repeat"], n["decided"]
		sc.Asked, sc.Pinged, sc.GoalsMet = n["asked"], n["pinged"], n["goal-met"]
		return nil
	}
	if err := fill(&this, weekStart, now.Add(time.Millisecond)); err != nil {
		return this, last, err
	}
	if err := fill(&last, prevStart, weekStart); err != nil {
		return this, last, err
	}
	// The feed keeps at most ConductorActivityKeep lines: all of them fit
	// one read.
	acts, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: owner, Limit: store.ConductorActivityKeep})
	if err != nil {
		return this, last, err
	}
	oldest := int64(0)
	var a, b []store.ConductorActivity
	for _, x := range acts {
		if oldest == 0 || x.At < oldest {
			oldest = x.At
		}
		switch {
		case x.At >= weekStart.UnixMilli():
			a = append(a, x)
		case x.At >= prevStart.UnixMilli():
			b = append(b, x)
		}
	}
	cut := len(acts) >= store.ConductorActivityKeep // the feed was cut at least once
	this.Responded, this.ResponseMedian = responseOf(a)
	last.Responded, last.ResponseMedian = responseOf(b)
	this.Partial = cut && oldest > weekStart.UnixMilli()
	last.Partial = cut && oldest > prevStart.UnixMilli()
	return this, last, nil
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
	sb.WriteString(line("Corrections from the person (as the Conductor logged them)", this.Corrections, last.Corrections, "down") + "\n")
	sb.WriteString(line("Repeated mistakes (a correction a rule already covered)", this.Repeats, last.Repeats, "to zero") + "\n")
	sb.WriteString(line("Question cards answered for the person (accepted)", this.DecidedAlone, last.DecidedAlone, "up") + "\n")
	sb.WriteString(line("Decisions put to the person", this.Asked, last.Asked, "down") + "\n")
	sb.WriteString(line("Notifications sent to the person", this.Pinged, last.Pinged, "down") + "\n")
	resp := "no flagged chat got an action"
	if this.Responded > 0 {
		resp = fmt.Sprintf("%d flagged chat(s), median %s from flagged to the Conductor's next action on it (any action: response time, not proof it was unblocked)", this.Responded, roundDur(this.ResponseMedian))
		if last.Responded > 0 {
			resp += fmt.Sprintf("; last week %s", roundDur(last.ResponseMedian))
		}
	}
	if this.Partial || last.Partial {
		resp += " [PARTIAL: the routine records do not reach back over the whole comparison]"
	}
	sb.WriteString("- Response to flagged chats: " + resp + " (should get faster)\n")
	sb.WriteString(line("Goals marked met (once per chat and goal revision)", this.GoalsMet, last.GoalsMet, "up"))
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
