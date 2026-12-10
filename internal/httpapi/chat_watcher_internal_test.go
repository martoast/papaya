package httpapi

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/conductor"
)

func TestWatcherSignals(t *testing.T) {
	var w watcher
	t0 := time.UnixMilli(1_800_000_000_000)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	busy := conductor.Chat{ID: "a", Name: "A", State: "working", Seq: 1}
	failed := conductor.Chat{ID: "b", Name: "B", State: "failed", Failure: "boom"}
	kinds := func(s []watchSignal) (out []string) {
		for _, x := range s {
			out = append(out, x.ChatID+":"+x.Kind)
		}
		return
	}
	if got := kinds(w.observe(conductor.Snapshot{Chats: []conductor.Chat{busy, failed}}, at(0))); len(got) != 0 {
		t.Fatalf("first look (already failed is not news): %v", got)
	}
	// A working chat whose events move is fine; one that goes quiet is silent.
	busy.Seq = 2
	if got := w.observe(conductor.Snapshot{Chats: []conductor.Chat{busy, failed}}, at(15)); len(got) != 0 {
		t.Fatalf("moving: %v", kinds(got))
	}
	if got := kinds(w.observe(conductor.Snapshot{Chats: []conductor.Chat{busy, failed}}, at(36))); len(got) != 1 || got[0] != "a:silent" {
		t.Fatalf("quiet for 21 min: %v", got)
	}
	// Reported episodes come back only after watchRepeatAfter.
	if got := w.observe(conductor.Snapshot{Chats: []conductor.Chat{busy, failed}}, at(60)); len(got) != 0 {
		t.Fatalf("repeat too soon: %v", kinds(got))
	}
	if got := kinds(w.observe(conductor.Snapshot{Chats: []conductor.Chat{busy, failed}}, at(160))); len(got) != 1 || got[0] != "a:silent" {
		t.Fatalf("after two hours silent again, the failure not: %v", got)
	}
	// A new episode (failed again after recovering) is reported at once.
	failed.State = "idle"
	w.observe(conductor.Snapshot{Chats: []conductor.Chat{failed}}, at(161))
	failed.State = "failed"
	if got := kinds(w.observe(conductor.Snapshot{Chats: []conductor.Chat{failed}}, at(162))); len(got) != 1 || got[0] != "b:failed" {
		t.Fatalf("new episode: %v", got)
	}
}

func TestWatcherEndingsTabsAndOffline(t *testing.T) {
	var w watcher
	t0 := time.UnixMilli(1_800_000_000_000)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	idle := conductor.Chat{ID: "q", Name: "Q", State: "working", Seq: 1}
	snap := func(cs ...conductor.Chat) conductor.Snapshot { return conductor.Snapshot{Chats: cs} }
	w.observe(snap(idle), at(0))
	// The turn ends (idle, seq moves): read only after watchAskedAfter.
	idle.State, idle.Seq = "idle", 2
	w.observe(snap(idle), at(1))
	if got := w.endings([]conductor.Chat{idle}, at(2)); len(got) != 0 {
		t.Fatalf("read too early: %v", got)
	}
	got := w.endings([]conductor.Chat{idle}, at(4))
	if len(got) != 1 {
		t.Fatalf("not read: %v", got)
	}
	sg, ok := w.ending(idle, "Tests pass.\n\nWant me to deploy it to main?", true, at(4))
	if !ok || sg.Kind != sigQuestion || !strings.Contains(sg.Detail, "deploy it to main?") {
		t.Fatalf("question: %+v %v", sg, ok)
	}
	// Read once per turn.
	if got := w.endings([]conductor.Chat{idle}, at(6)); len(got) != 0 {
		t.Fatalf("read twice: %v", got)
	}

	// Endings: a question in code is none; a promise with background work
	// running is kept; without it, it is not.
	for _, c := range []struct {
		text string
		bg   int
		want string
	}{
		{"Done.\n```\nif x? then\n```", 0, ""},
		{"I'm watching it and will tell you when training starts.", 1, ""},
		{"I'm watching it and will tell you when training starts.", 0, sigPromise},
		{"All 58 pass. Pushed to main.", 0, ""},
		{"Which do you prefer, A or B?\n", 0, sigQuestion},
	} {
		if got := endingKind(c.text, c.bg); got != c.want {
			t.Errorf("%q bg=%d: %q, want %q", c.text, c.bg, got, c.want)
		}
	}

	// A tab waiting on the person past the threshold; an offline machine
	// under a working chat (not an idle one).
	tab := conductor.Tab{Name: "Henry", Machine: "hp", State: "needs-you", Message: "deploy?"}
	work := conductor.Chat{ID: "o", Name: "O", Machine: "mac", State: "working", Seq: 1, Offline: true}
	nap := conductor.Chat{ID: "n", Name: "N", Machine: "mac", State: "idle", Seq: 1, Offline: true}
	w.observe(conductor.Snapshot{Chats: []conductor.Chat{work, nap}, Tabs: []conductor.Tab{tab}}, at(10))
	sigs := w.observe(conductor.Snapshot{Chats: []conductor.Chat{work, nap}, Tabs: []conductor.Tab{tab}}, at(21))
	var kinds []string
	for _, s := range sigs {
		kinds = append(kinds, s.ChatID+":"+s.Kind)
	}
	sort.Strings(kinds)
	if strings.Join(kinds, ",") != "o:offline,tab:hp/henry:waiting" {
		t.Fatalf("tab and offline: %v", kinds)
	}
}

// A chat with a goal that stops short of it, asking nothing, is stalled
// after watchStalledAfter; without a goal it is not.
func TestWatcherStalledShortOfAGoal(t *testing.T) {
	var w watcher
	t0 := time.UnixMilli(1_800_000_000_000)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ch := conductor.Chat{ID: "c", Name: "Colibri", State: "working", Seq: 1, Goal: "58/58 on omarchy2"}
	plain := conductor.Chat{ID: "p", Name: "P", State: "working", Seq: 1}
	snap := func() conductor.Snapshot { return conductor.Snapshot{Chats: []conductor.Chat{ch, plain}} }
	w.observe(snap(), at(0))
	ch.State, ch.Seq, plain.State, plain.Seq = "idle", 2, "idle", 2
	w.observe(snap(), at(1))
	words := "Task 124 passed. Tier G is 4 of 4 so far."
	check := func(m int) []string {
		var out []string
		for _, c := range w.endings(snap().Chats, at(m)) {
			if sg, ok := w.ending(c, words, true, at(m)); ok {
				out = append(out, sg.ChatID+":"+sg.Kind)
			}
		}
		return out
	}
	if got := check(4); len(got) != 0 {
		t.Fatalf("hurried an agent between steps: %v", got)
	}
	if got := check(7); len(got) != 1 || got[0] != "c:stalled" {
		t.Fatalf("stalled: %v", got)
	}
	if got := check(9); len(got) != 0 {
		t.Fatalf("reported twice: %v", got)
	}
}

// An agent with a goal that says it is finished is reported for checking;
// one that runs past its budget is reported once.
func TestWatcherClaimsAndBudget(t *testing.T) {
	var w watcher
	t0 := time.UnixMilli(1_800_000_000_000)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ch := conductor.Chat{ID: "c", Name: "Colibri", State: "working", Seq: 1, Goal: "suite 100%", GoalDone: "58/58 pass",
		GoalSetAt: t0.UnixMilli(), GoalBudgetMin: 30, GoalRev: 1, GoalSince: t0.UnixMilli()}
	w.observe(conductor.Snapshot{Chats: []conductor.Chat{ch}}, at(0))
	ch.State, ch.Seq = "idle", 2
	w.observe(conductor.Snapshot{Chats: []conductor.Chat{ch}}, at(1))
	var got []string
	for _, c := range w.endings([]conductor.Chat{ch}, at(4)) {
		// Words older than the goal never claim it.
		if _, ok := w.endingAt(c, "All 58 tasks passed in one run.", true, t0.UnixMilli()-1, at(4)); ok {
			t.Fatal("an answer older than the goal claimed it")
		}
		c := c
		w.chats[c.ID].endChecked = 0
		if sg, ok := w.endingAt(c, "All 58 tasks passed in one run. Results synced.", true, at(1).UnixMilli(), at(4)); ok {
			got = append(got, sg.Kind+"|"+sg.GoalDone)
		}
	}
	if len(got) != 1 || got[0] != "claims|58/58 pass" {
		t.Fatalf("claims: %v", got)
	}
	sigs := w.observe(conductor.Snapshot{Chats: []conductor.Chat{ch}}, at(31))
	if len(sigs) != 1 || sigs[0].Kind != sigBudget {
		t.Fatalf("budget: %+v", sigs)
	}
	if sigs := w.observe(conductor.Snapshot{Chats: []conductor.Chat{ch}}, at(45)); len(sigs) != 0 {
		t.Fatalf("budget twice: %+v", sigs)
	}
	// Paused and resumed (the deadline moves), or the budget edited: still
	// the same revision, no second notice.
	ch.GoalSetAt, ch.GoalBudgetMin = at(20).UnixMilli(), 25
	if sigs := w.observe(conductor.Snapshot{Chats: []conductor.Chat{ch}}, at(60)); len(sigs) != 0 {
		t.Fatalf("budget again after a pause: %+v", sigs)
	}
	for _, s := range []string{"Task 124 passed. Tier G is 4 of 4 so far.", "Running the next batch now."} {
		if doneRE.MatchString(s) {
			t.Errorf("not a claim: %q", s)
		}
	}
}

func TestParseTimerAt(t *testing.T) {
	loc := time.FixedZone("PST", -8*3600)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, loc)
	got, err := parseTimerAt("12:45", now, loc)
	if err != nil || !got.Equal(time.Date(2026, 12, 10, 12, 45, 0, 0, loc)) {
		t.Fatalf("later today: %v %v", got, err)
	}
	got, err = parseTimerAt("09:00", now, loc)
	if err != nil || !got.Equal(time.Date(2026, 12, 11, 9, 0, 0, 0, loc)) {
		t.Fatalf("tomorrow: %v %v", got, err)
	}
	if _, err := parseTimerAt("2026-12-10T15:00:00-08:00", now, loc); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"noon", "24:00", "12:60", "12"} {
		if _, err := parseTimerAt(bad, now, loc); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
