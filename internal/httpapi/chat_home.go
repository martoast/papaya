package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// Home (Alex, 2026-12-10, after a friend's Glasshouse): the first page the
// person lands on, so they never lose track of what is going on. The hub
// computes every fact on it from what it records (what waits on them, what
// is moving, what looks stuck, what got done today), so the page is right
// and instant even when the Conductor is busy; the Conductor's words (its
// latest brief) are shown as its own, with when they were written.

// Limits of the page.
const (
	homeMoving       = 12
	homeStuck        = 8
	homeDone         = 12
	homeStuckFor     = 6 * time.Hour  // how long a watcher notice stays on the page
	homeBriefFor     = 20 * time.Hour // how old the Conductor's brief may be
	homeAttentionFor = 24 * time.Hour // how long a chat's own condition counts as stuck
	homeBgSilentFor  = 6 * time.Hour  // how long background work may be silent before Home names it
)

// HomeView is GET /api/chat/home.
type HomeView struct {
	At          int64         `json:"at"`
	ConductorID string        `json:"conductorId,omitempty"`
	Brief       *HomeBrief    `json:"brief"`
	Needs       []WaitingItem `json:"needs"`
	Moving      []HomeChat    `json:"moving"`
	Stuck       []HomeStuck   `json:"stuck"`
	Done        []HomeDone    `json:"done"`
}

// HomeBrief is the Conductor's latest brief, in its own words (By
// "conductor": sent with notify_person brief), owner-scoped like the rest of
// what it writes. The hub's own summary (no Conductor) is not shown: it
// quotes watcher lines about chats the person may no longer see, and Home's
// facts already say what it would (Sol on home-d6c84a4, 3).
type HomeBrief struct {
	Text string `json:"text"`
	At   int64  `json:"at"`
	By   string `json:"by"`
}

// HomeChat is a chat moving toward its goal (or working).
type HomeChat struct {
	ChatID string `json:"chatId"`
	Name   string `json:"name"`
	State  string `json:"state"` // working | idle | needs-you
	Goal   string `json:"goal,omitempty"`
	Done   string `json:"done,omitempty"` // how its goal is judged met
	At     int64  `json:"at"`             // its last change
}

// HomeStuck is a chat the watcher flagged, and what the Conductor did.
type HomeStuck struct {
	ChatID string `json:"chatId"`
	Name   string `json:"name"`
	What   string `json:"what"`
	Doing  string `json:"doing,omitempty"`
	At     int64  `json:"at"`
}

// HomeDone is something finished today.
type HomeDone struct {
	ID       string `json:"id"`   // goal:<chat id> | decision:<id>: its details (GET /api/chat/home/done/{id})
	Kind     string `json:"kind"` // goal | decision
	Title    string `json:"title"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	At       int64  `json:"at"`
}

// needRank orders what needs the person: what blocks an agent now first.
var needRank = map[string]int{"approval": 0, "question": 1, "decision": 2, "asked": 3}

// rankNeeds sorts what waits on the person: by kind (an approval or a
// question holds an agent mid-turn), then the longest waiting first.
func rankNeeds(items []WaitingItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := needRank[items[i].Kind], needRank[items[j].Kind]
		if a != b {
			return a < b
		}
		return items[i].At < items[j].At
	})
}

// homeFor builds login's Home. It names the chats it shows (named), for
// the handoff check.
func (s *Server) homeFor(ctx context.Context, login string) (HomeView, map[string]bool, error) {
	c := s.chat
	now := c.now()
	v := HomeView{At: now.UnixMilli(), Needs: []WaitingItem{}, Moving: []HomeChat{}, Stuck: []HomeStuck{}, Done: []HomeDone{}}
	named := map[string]bool{}
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(login)
	if err != nil {
		return v, nil, err
	}
	sc.ownOnly = true
	cs, err := b.chats(ctx, sc)
	if err != nil {
		return v, nil, err
	}
	needs, err := s.waitingForChats(ctx, login, cs)
	if err != nil {
		return v, nil, err
	}
	// The whole waiting list: what the entry counts, Home has (it folds old
	// plain-text asks away by default, still one tap away).
	rankNeeds(needs)
	if needs != nil {
		v.Needs = needs
	}
	for _, it := range needs {
		if it.ChatID != "" {
			named[it.ChatID] = true
		}
	}

	byID := map[string]agent.Thread{}
	zone := c.zoneOf(ctx, login)
	y, m, d := now.In(zone).Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, zone).UnixMilli()
	for _, t := range cs {
		byID[t.ID] = t
		if t.Conductor {
			// Only a live Conductor the person may use: named, so the
			// handoff checks it again.
			if t.ArchivedAt == 0 && t.DeletingAt == 0 {
				v.ConductorID = t.ID
				named[t.ID] = true
			}
			continue
		}
		if t.ArchivedAt != 0 || t.SettledAt != 0 || t.DeletingAt != 0 {
			continue
		}
		g := t.Goal.Decode()
		if g != nil && g.State == agent.GoalMet && g.MetAt >= midnight {
			v.Done = append(v.Done, HomeDone{ID: fmt.Sprintf("goal:%s:%d:%d", t.ID, g.Rev, g.MetAt), Kind: "goal", Title: g.Text, ChatID: t.ID, ChatName: peers.ThreadName(t), At: g.MetAt})
			named[t.ID] = true
		}
		state := chatState(t)
		active := g != nil && g.State == agent.GoalActive
		if state != "working" && !active {
			continue
		}
		hc := HomeChat{ChatID: t.ID, Name: peers.ThreadName(t), State: state, At: t.UpdatedAt}
		if active {
			hc.Goal, hc.Done = g.Text, g.Done
		}
		v.Moving = append(v.Moving, hc)
	}
	// Working first, then what changed most recently.
	sort.SliceStable(v.Moving, func(i, j int) bool {
		wi, wj := v.Moving[i].State == "working", v.Moving[j].State == "working"
		if wi != wj {
			return wi
		}
		return v.Moving[i].At > v.Moving[j].At
	})
	if len(v.Moving) > homeMoving {
		v.Moving = v.Moving[:homeMoving]
	}
	for _, hc := range v.Moving {
		named[hc.ChatID] = true
	}

	// What the watcher flagged lately, per chat, unless the chat is moving
	// again since (a run started after the notice) or the person must act on
	// its row now (a condition on the thread itself).
	for _, t := range cs {
		if t.Conductor || t.ArchivedAt != 0 || t.SettledAt != 0 || t.DeletingAt != 0 || t.Attention.Kind == "" || t.UpdatedAt < now.Add(-homeAttentionFor).UnixMilli() {
			continue // a condition on a chat nobody touched for a day is not today's
		}
		v.Stuck = append(v.Stuck, HomeStuck{ChatID: t.ID, Name: peers.ThreadName(t), What: t.Attention.Text, At: t.UpdatedAt})
		named[t.ID] = true
	}
	// Background work the agent has said nothing of for long, in a chat
	// with no run (Astra): named for the person to look at, never called
	// failed. A watcher may well be silent by design; a lost end leaves a
	// task listed that ended long ago. Either way only the person can tell.
	for _, t := range cs {
		if named[t.ID] || t.Conductor || t.ArchivedAt != 0 || t.SettledAt != 0 || t.DeletingAt != 0 || t.ActiveRunID != "" {
			continue
		}
		if st, ok := silentBackground(t, now); ok {
			v.Stuck = append(v.Stuck, st)
			named[t.ID] = true
		}
	}
	lines, err := c.opts.Store.ListConductorActivity(ctx, store.ActivityFilter{Owner: login, SinceAt: now.Add(-homeBriefFor).UnixMilli(), Limit: 400})
	if err == nil {
		seen := map[string]bool{}
		for _, st := range v.Stuck {
			seen[st.ChatID] = true
		}
		doing := map[string]store.ConductorActivity{} // the newest "acted" per chat
		for _, l := range lines {                     // newest first
			switch {
			case l.Kind == activityActed && l.ChatID != "":
				if _, ok := doing[l.ChatID]; !ok {
					doing[l.ChatID] = l
				}
			case l.Kind == activityPinged && v.Brief == nil && strings.HasPrefix(l.Text, briefConductorPrefix):
				v.Brief = &HomeBrief{Text: strings.TrimPrefix(l.Text, briefConductorPrefix), At: l.At, By: "conductor"}
			case l.Kind == activityNoticed && l.ChatID != "" && !seen[l.ChatID] && l.At >= now.Add(-homeStuckFor).UnixMilli():
				seen[l.ChatID] = true
				t, ok := byID[l.ChatID]
				if !ok || t.ArchivedAt != 0 || t.SettledAt != 0 || t.DeletingAt != 0 || c.runStartedAfter(ctx, t, l.At) {
					continue
				}
				// Resolved since the notice (Alex, 2026-12-11: Sol showed as
				// stuck after it had finished): its goal met after it, or the
				// Conductor cleared the goal after it and it is still clear.
				// A routine action (a send, an interruption) resolves nothing
				// (Sol).
				g := t.Goal.Decode()
				if g != nil && g.State == agent.GoalMet && g.MetAt >= l.At {
					continue
				}
				if g == nil && t.Goal.ClearedAt() >= l.At {
					continue
				}
				st := HomeStuck{ChatID: l.ChatID, Name: peers.ThreadName(t), What: l.Text, At: l.At}
				if a, ok := doing[l.ChatID]; ok && a.At >= l.At {
					st.Doing = a.Text
				}
				v.Stuck = append(v.Stuck, st)
				named[l.ChatID] = true
			}
		}
	}
	if len(v.Stuck) > homeStuck {
		v.Stuck = v.Stuck[:homeStuck]
	}

	// Decisions the person answered today.
	if ds, err := c.opts.Store.ListAnsweredDecisions(ctx, login, midnight); err == nil {
		for _, dd := range ds {
			if dd.ChatID != "" {
				t, ok := byID[dd.ChatID]
				if !ok {
					continue // a chat they may no longer see
				}
				named[dd.ChatID] = true
				v.Done = append(v.Done, HomeDone{ID: "decision:" + strconv.FormatInt(dd.ID, 10), Kind: "decision", Title: dd.Title + ": " + dd.Answer, ChatID: dd.ChatID, ChatName: peers.ThreadName(t), At: dd.ClosedAt})
				continue
			}
			v.Done = append(v.Done, HomeDone{ID: "decision:" + strconv.FormatInt(dd.ID, 10), Kind: "decision", Title: dd.Title + ": " + dd.Answer, At: dd.ClosedAt})
		}
	}
	sort.SliceStable(v.Done, func(i, j int) bool { return v.Done[i].At > v.Done[j].At })
	if len(v.Done) > homeDone {
		v.Done = v.Done[:homeDone]
	}
	return v, named, nil
}

// runStartedAfter reports whether any run of t actually started after at
// (it moved on since a notice, whether that run is still going or ended).
func (c *Chat) runStartedAfter(ctx context.Context, t agent.Thread, at int64) bool {
	runs, err := c.opts.Store.ListRuns(ctx, t.ID)
	if err != nil {
		return false
	}
	for _, r := range runs {
		if r.StartedAt > at {
			return true
		}
	}
	return false
}

// getHome is GET /api/chat/home: the caller's Home, handed to the
// connection through the protected bounded handoff (guardedWriter): every
// chat it names is checked again under the gate as it is written, as for
// the waiting list.
func (s *Server) getHome(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	c := s.chat
	gen, at := c.gen.Load(), c.now()
	v, named, err := s.homeFor(r.Context(), f.login)
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	body, err := json.Marshal(v)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not build the page")
		return
	}
	check := s.serveCheck(r, f, gen, at, func(ctx context.Context, sc scope) (bool, error) {
		if sc.user != f.login {
			return false, nil
		}
		for id := range named {
			t, err := c.opts.Store.GetThread(ctx, id)
			if err != nil || !s.chatSees(sc, t) {
				return false, err
			}
		}
		return true, nil
	})
	timeout := c.opts.SocketWriteTimeout
	if timeout <= 0 {
		timeout = defaultHandoffTimeout
	}
	gw := &guardedWriter{w: w, rc: http.NewResponseController(w), timeout: timeout, check: check, c: c}
	h := gw.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "private, no-store")
	_, _ = gw.Write(body)
}

// HomeDoneDetail is one finished item opened in Home's "Done today": the
// hub's facts about it, and for a goal the Conductor's account of what was
// done and how (its own words, written when it marked the goal met).
type HomeDoneDetail struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	ChatID   string `json:"chatId,omitempty"`
	ChatName string `json:"chatName,omitempty"`
	At       int64  `json:"at"`
	// A goal.
	Done      string `json:"done,omitempty"`      // its done criteria
	Summary   string `json:"summary,omitempty"`   // what was done and how, in its writer's words
	SummaryBy string `json:"summaryBy,omitempty"` // "Conductor" or "you"
	Partial   bool   `json:"partial,omitempty"`   // the counts stop at the oldest item read
	Evidence  string `json:"evidence,omitempty"`  // what it was judged met on
	Took      int64  `json:"took,omitempty"`      // ms from the goal to met
	Turns     int    `json:"turns,omitempty"`     // runs of the chat in that time
	Files     int    `json:"files,omitempty"`     // file change items in those runs
	Commands  int    `json:"commands,omitempty"`  // commands run in them
	LastWords string `json:"lastWords,omitempty"` // the agent's last message (its own recap)
	// A decision.
	Question string `json:"question,omitempty"`
	Context  string `json:"context,omitempty"`
	Answer   string `json:"answer,omitempty"`
	Picked   bool   `json:"picked,omitempty"`  // the answer is one of its options (else their own words)
	Relayed  bool   `json:"relayed,omitempty"` // the hub accepted its pick for delivery to the chat as a verified selection
}

// homeDoneItems is how far back a goal's chat is read for its counts (a
// variable for tests).
var homeDoneItems = 2000

// doneDetail is login's finished item id, with the chats it names; an
// error when it is not theirs, not finished, or about a chat they cannot see.
func (s *Server) doneDetail(ctx context.Context, login, id string) (HomeDoneDetail, map[string]bool, error) {
	c := s.chat
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(login)
	if err != nil {
		return HomeDoneDetail{}, nil, err
	}
	sc.ownOnly = true
	visible := func(chatID string) (agent.Thread, bool) {
		t, err := c.opts.Store.GetThread(ctx, chatID)
		if err != nil || t.Owner != login || t.DeletingAt != 0 || !s.chatSees(sc, t) {
			return agent.Thread{}, false
		}
		return t, true
	}
	errGone := errors.New("not found")
	kind, rest, _ := strings.Cut(id, ":")
	switch kind {
	case "goal":
		// goal:<chat>:<rev>:<met at>: the goal as it was met; a goal replaced
		// or reopened since is not this one (Sol, home-done-72a16bf 2).
		f := strings.Split(rest, ":")
		if len(f) != 3 {
			return HomeDoneDetail{}, nil, errGone
		}
		rev, err1 := strconv.ParseInt(f[1], 10, 64)
		metAt, err2 := strconv.ParseInt(f[2], 10, 64)
		t, ok := visible(f[0])
		if err1 != nil || err2 != nil || !ok {
			return HomeDoneDetail{}, nil, errGone
		}
		g := t.Goal.Decode()
		if g == nil || g.State != agent.GoalMet || g.Rev != rev || g.MetAt != metAt {
			return HomeDoneDetail{}, nil, errGone
		}
		d := HomeDoneDetail{ID: id, Kind: "goal", Title: g.Text, ChatID: t.ID, ChatName: peers.ThreadName(t), At: g.MetAt,
			Done: g.Done, Summary: g.Summary, SummaryBy: g.SummaryBy, Evidence: g.Note}
		if g.MetAt > g.Since && g.Since > 0 {
			d.Took = g.MetAt - g.Since
		}
		// The work of this goal: the runs that started after it was set and
		// had finished by the time it was met; neither a run still going
		// then nor a later turn.
		in := map[string]bool{}
		if runs, err := c.opts.Store.ListRuns(ctx, t.ID); err == nil {
			for _, r := range runs {
				if r.StartedAt >= g.Since && r.CompletedAt != 0 && r.CompletedAt <= g.MetAt {
					in[r.ID] = true
				}
			}
		}
		d.Turns = len(in)
		if snap, err := c.opts.Store.Snapshot(ctx, t.ID, homeDoneItems); err == nil {
			if len(snap.Items) >= homeDoneItems {
				d.Partial = true // the read stopped at its cap: older steps may be missing
			}
			for _, it := range snap.Items {
				// An item of the goal's runs, as it stood by the time the goal
				// was met (nothing that finished or changed after it).
				if !in[it.RunID] || it.StartedAt > g.MetAt || (it.CompletedAt != 0 && it.CompletedAt > g.MetAt) {
					continue
				}
				switch it.Type {
				case agent.ItemFileChange:
					d.Files++
				case agent.ItemCommand:
					d.Commands++
				case agent.ItemAssistantMessage:
					var am agent.AssistantMessage
					if it.Status == agent.ItemCompleted && json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
						d.LastWords = tail(am.Text, 700) // the last one in the window wins
					}
				}
			}
		}
		return d, map[string]bool{t.ID: true}, nil
	case "decision":
		n, err := strconv.ParseInt(rest, 10, 64)
		if err != nil {
			return HomeDoneDetail{}, nil, errGone
		}
		dd, err := c.opts.Store.GetDecision(ctx, n)
		if err != nil || dd.Owner != login || dd.ClosedAt == 0 || dd.Answer == "" {
			return HomeDoneDetail{}, nil, errGone
		}
		d := HomeDoneDetail{ID: id, Kind: "decision", Title: dd.Title + ": " + dd.Answer, At: dd.ClosedAt,
			Question: dd.Title, Context: dd.Context, Answer: dd.Answer, Relayed: dd.GrantSentAt != 0}
		// Picked only when the hub recorded an option picked alone (the
		// pick a relay may carry); free words that read like an option are
		// still their answer (Sol, home-done-bab4be5 3).
		d.Picked = dd.Chosen != "" && dd.Chosen == dd.Answer
		named := map[string]bool{}
		if dd.ChatID != "" {
			t, ok := visible(dd.ChatID)
			if !ok {
				return HomeDoneDetail{}, nil, errGone
			}
			d.ChatID, d.ChatName = t.ID, peers.ThreadName(t)
			named[t.ID] = true
		}
		return d, named, nil
	}
	return HomeDoneDetail{}, nil, errGone
}

// getHomeDone is GET /api/chat/home/done/{id}: one finished item's details,
// handed off as Home is (every chat it names checked again under the gate).
func (s *Server) getHomeDone(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if s.chat == nil || !ok || f.login == "" {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	c := s.chat
	gen, at := c.gen.Load(), c.now()
	d, named, err := s.doneDetail(r.Context(), f.login, r.PathValue("id"))
	if err != nil {
		writeRefusal(w, http.StatusNotFound, codeNotFound, "no such finished item")
		return
	}
	body, err := json.Marshal(d)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not build it")
		return
	}
	check := s.serveCheck(r, f, gen, at, func(ctx context.Context, sc scope) (bool, error) {
		if sc.user != f.login {
			return false, nil
		}
		for id := range named {
			t, err := c.opts.Store.GetThread(ctx, id)
			if err != nil || !s.chatSees(sc, t) {
				return false, err
			}
		}
		return true, nil
	})
	timeout := c.opts.SocketWriteTimeout
	if timeout <= 0 {
		timeout = defaultHandoffTimeout
	}
	gw := &guardedWriter{w: w, rc: http.NewResponseController(w), timeout: timeout, check: check, c: c}
	h := gw.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "private, no-store")
	_, _ = gw.Write(body)
}

// silentBackground is t's Home entry when every background task it lists
// has been silent (no start or progress line) for homeBgSilentFor: the
// newest word of any of them, and what they are.
func silentBackground(t agent.Thread, now time.Time) (HomeStuck, bool) {
	tasks := t.Background.Tasks()
	if len(tasks) == 0 {
		return HomeStuck{}, false
	}
	var last int64
	kinds := map[string]int{}
	for _, b := range tasks {
		at := b.LastAt
		if at == 0 {
			at = b.StartedAt
		}
		if at == 0 {
			return HomeStuck{}, false // nothing to measure silence by
		}
		last = max(last, at)
		kinds[b.Kind]++
	}
	silent := now.Sub(time.UnixMilli(last))
	if silent < homeBgSilentFor {
		return HomeStuck{}, false
	}
	var what []string
	for _, k := range []string{agent.BgWorkflow, agent.BgSubagent, agent.BgCommand, agent.BgMonitor} {
		if n := kinds[k]; n > 0 {
			what = append(what, fmt.Sprintf("%d %s", n, bgNoun(k, n)))
		}
	}
	text := fmt.Sprintf("background work (%s) has said nothing for %s; it may still be running. Open the chat to check, or stop it there.",
		strings.Join(what, ", "), roundHours(silent))
	return HomeStuck{ChatID: t.ID, Name: peers.ThreadName(t), What: text, At: last}, true
}

// bgNouns are the words for a kind of background task, one and many.
var bgNouns = map[string][2]string{
	agent.BgWorkflow: {"swarm", "swarms"}, agent.BgSubagent: {"subagent", "subagents"},
	agent.BgCommand: {"command", "commands"}, agent.BgMonitor: {"watcher", "watchers"},
}

func bgNoun(kind string, n int) string {
	if n == 1 {
		return bgNouns[kind][0]
	}
	return bgNouns[kind][1]
}

// roundHours is a long silence in words: "7 h", "2 days".
func roundHours(d time.Duration) string {
	h := int(d.Hours())
	if h >= 48 {
		return fmt.Sprintf("%d days", h/24)
	}
	return fmt.Sprintf("%d h", h)
}
