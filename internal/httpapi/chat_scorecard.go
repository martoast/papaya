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
	activityCorrected = "corrected" // the person corrected the Conductor (from a turn they started)
	activityRepeat    = "repeat"    // ...on something a standing rule already said
	activityAsked     = "asked"     // the Conductor put a decision to the person
	activityGoalMet   = "goal-met"  // the Conductor marked a goal met (once per chat and revision)
	activityDecided   = "decided"   // a question card the Conductor answered for the person, accepted
)

// learnedSuffix marks a rule the Conductor took from the person's
// correction: proposed by it, not confirmed by them.
const learnedSuffix = ", proposed by the Conductor from your correction)"

// LogCorrection is the Conductor's log_correction (Sol, learning-6af5aaa 2):
// it is grounded in a turn the person started (their message is the
// correction's source, and each source counts once); the rule it takes
// joins its standing instructions labelled as its own proposal, unless a
// standing rule says exactly that already (a repeated mistake). The score
// line is written first and must be kept, or nothing is.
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
	// The source: the person's own message of this turn.
	if me.ActiveRunID == "" {
		return "", errors.New("log a correction in the turn where the person made it")
	}
	run, err := c.opts.Store.GetRun(ctx, me.ActiveRunID)
	if err != nil {
		return "", errors.New("could not read this turn; retry")
	}
	if run.Origin != agent.OriginHuman && run.Origin != agent.OriginVoice {
		return "", errors.New("a correction comes from the person: log it in a turn they started")
	}
	source := run.UserItemID
	c.ledgerMu.Lock()
	defer c.ledgerMu.Unlock()
	if prior, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: me.Owner, SinceAt: c.now().Add(-31 * 24 * time.Hour).UnixMilli(), Limit: store.ConductorActivityKeep * 4}); err == nil {
		for _, a := range prior {
			if (a.Kind == activityCorrected || a.Kind == activityRepeat) && a.ChatID == source {
				return "this correction (the person's message of this turn) is already logged", nil
			}
		}
	}
	// Still its owner's live Conductor, now.
	if src, err := c.opts.Store.GetThread(ctx, me.ID); err != nil || !src.Conductor || src.Owner != me.Owner || src.DeletingAt != 0 {
		return "", errNotConductor
	}
	l, err := c.ledger(ctx, me.Owner)
	if err != nil {
		return "", err
	}
	kind, had := activityCorrected, ""
	if rule != "" {
		if had = sameRule(l.Standing, rule); had != "" {
			kind = activityRepeat
		}
	}
	// The score line first: if it cannot be kept, nothing is.
	if _, err := c.opts.Store.AddConductorActivity(ctx, store.ConductorActivity{Owner: me.Owner, At: c.now().UnixMilli(), Kind: kind,
		ChatID: source, Text: "corrected: " + what}); err != nil {
		return "", errors.New("could not log the correction; retry")
	}
	b.s.events.publish(me.Owner, map[string]any{"type": "conductor.activity"})
	switch {
	case rule == "":
		return "correction logged", nil
	case had != "":
		return fmt.Sprintf("correction logged as a REPEATED mistake: your standing rule already said %q. Follow it; if it was unclear, rewrite it with ledger_set", had), nil
	}
	l.Standing = append(l.Standing, rule+" ("+c.now().In(c.zoneOf(ctx, me.Owner)).Format("2006-01-02")+learnedSuffix)
	body, err := l.Encode()
	if err == nil {
		err = c.opts.Store.PutLedger(ctx, me.Owner, body, c.now().UnixMilli())
	}
	if err != nil {
		return "", fmt.Errorf("the correction is logged, but the rule could not be kept: %v", err)
	}
	return "correction logged; the rule is in your standing instructions as your proposal (the person can confirm or change it)", nil
}

// sameRule is the standing rule that says exactly rule (compared without
// case, punctuation and the date-and-source note a learned rule carries),
// or "".
func sameRule(standing []string, rule string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		if i := strings.LastIndex(s, " ("); i > 0 && strings.HasSuffix(s, strings.ToLower(learnedSuffix)) {
			s = s[:i] // only the note a learned rule carries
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
		if norm(s) == want {
			return s
		}
	}
	return ""
}

// scorecard is one week's measures.
type scorecard struct {
	Corrections, Repeats int
	DecidedAlone, Asked  int
	// Responded is how many flagged chats got a next action from the
	// Conductor, ResponseMedian the median time to it (any action on that
	// chat: it measures response, not that the chat was unblocked).
	Responded      int
	ResponseMedian time.Duration
	GoalsMet       int // marked met by the Conductor, once per chat and goal revision
	// Incomplete: the records do not reach back over the whole week (the
	// routine feed was cut), so the response measure is partial.
	Incomplete bool
}

// scoreOf computes a scorecard from activity lines (any order). Each score
// line counts once by what it names (a request, a goal revision, the
// person's message), however often it was recorded.
func scoreOf(acts []store.ConductorActivity) scorecard {
	var sc scorecard
	sorted := append([]store.ConductorActivity(nil), acts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].At < sorted[j].At })
	seen := map[string]bool{}
	once := func(kind, key string) bool {
		k := kind + "\x00" + key
		if seen[k] {
			return false
		}
		seen[k] = true
		return true
	}
	flaggedSince := map[string]int64{}
	var waits []time.Duration
	for _, a := range sorted {
		switch a.Kind {
		case activityCorrected:
			if once("c", a.ChatID+a.Text) {
				sc.Corrections++
			}
		case activityRepeat:
			if once("c", a.ChatID+a.Text) {
				sc.Corrections++
				sc.Repeats++
			}
		case activityAsked, activityPinged:
			sc.Asked++
		case activityGoalMet:
			if once("g", a.Text) {
				sc.GoalsMet++
			}
		case activityDecided:
			if once("d", a.Text) {
				sc.DecidedAlone++
			}
		case activityNoticed:
			if a.ChatID != "" {
				if _, ok := flaggedSince[a.ChatID]; !ok {
					flaggedSince[a.ChatID] = a.At
				}
			}
		case activityActed:
			if since, ok := flaggedSince[a.ChatID]; ok && a.ChatID != "" {
				waits = append(waits, time.Duration(a.At-since)*time.Millisecond)
				delete(flaggedSince, a.ChatID)
			}
		}
	}
	sc.Responded = len(waits)
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		sc.ResponseMedian = waits[len(waits)/2]
	}
	return sc
}

// weekScores is owner's scorecard for the 7 days before now and the 7
// before those.
func (c *Chat) weekScores(ctx context.Context, owner string, now time.Time) (this, last scorecard, err error) {
	from := now.Add(-14 * 24 * time.Hour).UnixMilli()
	limit := store.ConductorActivityKeep * 4
	acts, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: owner, SinceAt: from, Limit: limit})
	if err != nil {
		return scorecard{}, scorecard{}, err
	}
	// Score lines are kept whole for 30 days; the routine lines the response
	// measure needs are cut to the newest few hundred, so a week they do not
	// reach back over is marked incomplete rather than read as better.
	oldestRoutine := int64(0)
	for _, x := range acts {
		if (x.Kind == activityNoticed || x.Kind == activityActed) && (oldestRoutine == 0 || x.At < oldestRoutine) {
			oldestRoutine = x.At
		}
	}
	routineCut := false
	if all, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: owner, Limit: limit}); err == nil && len(all) > 0 {
		var routine int
		for _, x := range all {
			if x.Kind != activityCorrected && x.Kind != activityRepeat && x.Kind != activityAsked && x.Kind != activityGoalMet && x.Kind != activityDecided {
				routine++
			}
		}
		routineCut = routine >= store.ConductorActivityKeep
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
	this, last = scoreOf(a), scoreOf(b)
	if routineCut && oldestRoutine > split {
		this.Incomplete = true
	}
	if routineCut && oldestRoutine > from {
		last.Incomplete = true
	}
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
	sb.WriteString(line("Corrections from the person", this.Corrections, last.Corrections, "down") + "\n")
	sb.WriteString(line("Repeated mistakes (a correction a standing rule already covered)", this.Repeats, last.Repeats, "to zero") + "\n")
	sb.WriteString(line("Question cards answered for the person (accepted)", this.DecidedAlone, last.DecidedAlone, "up") + "\n")
	sb.WriteString(line("Times the person was asked or pinged", this.Asked, last.Asked, "down") + "\n")
	resp := "no flagged chat got an action"
	if this.Responded > 0 {
		resp = fmt.Sprintf("%d flagged chat(s), median %s from flagged to the Conductor's next action on it (any action: response time, not proof it was unblocked)", this.Responded, roundDur(this.ResponseMedian))
		if last.Responded > 0 {
			resp += fmt.Sprintf("; last week %s", roundDur(last.ResponseMedian))
		}
	}
	if this.Incomplete || last.Incomplete {
		resp += " [INCOMPLETE: the routine records do not reach back over the whole comparison]"
	}
	sb.WriteString("- Response to flagged chats: " + resp + " (should get faster)\n")
	sb.WriteString(line("Goals marked met by the Conductor (once per chat and goal)", this.GoalsMet, last.GoalsMet, "up"))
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
