package threads

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	ho "github.com/martoast/papaya/internal/threads/handoff"
)

func TestSwitchBriefReachesTheNewEngine(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	if err := h.m.cfg.Store.CreateProject(context.Background(), agent.Project{ID: "p1", Owner: "alice", Name: "Shop", Brief: "NEVER-TOUCH-PROD", Rev: 1}); err != nil {
		t.Fatal(err)
	}
	pid := "p1"
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, ProjectID: &pid}); !ack.OK {
		t.Fatal(ack)
	}
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	if !strings.Contains(userLines(h, th.ID)[0], "NEVER-TOUCH-PROD") {
		t.Fatal("setup: first engine not briefed")
	}
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	if !strings.Contains(userLines(h, th.ID)[1], "NEVER-TOUCH-PROD") {
		t.Fatalf("A: the new engine never got the project brief:\n%s", userLines(h, th.ID)[1])
	}
}

func TestFailedSwitchBackHandsOverAgain(t *testing.T) {
	h := switchHarness(t)
	var mute atomic.Bool
	th := h.create(openingAgent(&mute))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "rename main.go to app.go")
	h.waitIdle(th.ID, 2)
	chooseAgent(h, th.ID, agent.KindClaude, "")
	closeOld(t, h, th.ID, 2)
	mute.Store(true)
	h.send(th.ID, "first try")
	waitFor(t, "written", func() bool { return len(userLines(h, th.ID)) == 3 })
	h.r.exit(th.ID, "crash", 1)
	waitFor(t, "failed", func() bool { rs := h.runs(th.ID); return len(rs) == 3 && !rs[2].Status.Active() })
	it, hf := handoffOf(t, h, h.runs(th.ID)[2].HandoffItemID)
	t.Logf("handoff status %s, tells the person: %q", it.Status, hf.Error)
	mute.Store(false)
	h.send(th.ID, "second try")
	h.waitIdle(th.ID, 4)
	if !strings.Contains(userLines(h, th.ID)[3], "app.go") {
		t.Fatalf("B: what the other engine did is never handed over:\n%s", userLines(h, th.ID)[3])
	}
}

func TestFailedRotationHandsOverAgain(t *testing.T) {
	h := rotationHarness(t)
	var tokens atomic.Int64
	var mute atomic.Bool
	tokens.Store(650_000)
	th := h.createConductor(usageAgent(openingAgent(&mute), &tokens))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	closeOld(t, h, th.ID, 1)
	tokens.Store(20_000)
	mute.Store(true)
	h.send(th.ID, "first try")
	waitFor(t, "written", func() bool { return len(userLines(h, th.ID)) == 2 })
	h.r.exit(th.ID, "crash", 1)
	waitFor(t, "failed", func() bool { rs := h.runs(th.ID); return len(rs) == 2 && !rs[1].Status.Active() })
	mute.Store(false)
	h.send(th.ID, "second try")
	h.waitIdle(th.ID, 3)
	if !strings.Contains(userLines(h, th.ID)[2], "LEDGER-AND-OVERVIEW") {
		t.Fatalf("C: the fresh Conductor starts blank:\n%s", userLines(h, th.ID)[2])
	}
}

func TestQuestionAnswersCarried(t *testing.T) {
	q := agent.Item{ID: "q1", RunID: "r1", Type: agent.ItemQuestion}
	var err error
	if q.Payload, err = marshal(agent.Question{RequestID: "x", Answers: map[string]string{"Which database?": "POSTGRES-ONLY"}}); err != nil {
		t.Fatal(err)
	}
	in := ho.Input{Items: []agent.Item{q}, RunOrdinal: map[string]int{"r1": 1}}
	if !strings.Contains(ho.Build(in).Text, "POSTGRES-ONLY") {
		t.Error("E1: an answered question is not in the handoff")
	}
	out, _ := ho.History("t", in.Items, []ho.HistoryRun{{ID: "r1", Ordinal: 1}}, ho.HistoryQuery{Query: "POSTGRES-ONLY"}, false)
	if !strings.Contains(out, "item q1") {
		t.Errorf("E2: chat_history cannot find it either: %s", out)
	}
}

// Claude, then Codex, then Claude on another account that keeps its sessions
// in the same place: the first session is resumed, with what it missed.
func TestReturnToClaudeOnAnotherAccountResumes(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOK-C1"}, {token: "TOK-C2"}, {token: "TOK-C3"}}}
	h := hubHarness(t, creds, true)
	h.idleClose = idleAfter
	h.adapters = map[string]agent.Adapter{agent.KindClaude: h.adapters[agent.KindClaude], kindOther: otherKind{claude.Adapter{}, kindOther}}
	if h.adapters[agent.KindClaude] == nil {
		h.adapters[agent.KindClaude] = claude.Adapter{}
	}
	h.m.Close()
	h.m = h.newManager()
	th, err := h.m.CreateThread(context.Background(), agent.Caller{Login: "alice"}, ThreadSpec{
		Machine: "box", SSHUser: "dev", Cwd: "/work", Agent: agent.KindClaude, Account: "hub:acct_c1", PermMode: agent.ModeAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	first := h.thread(th.ID).NativeSessionID
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "rename main.go to app.go")
	h.waitIdle(th.ID, 2)
	kind, acct2 := agent.KindClaude, "hub:acct_c2"
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Agent: &kind, Account: &acct2}); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 2)
	h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	h.r.mu.Lock()
	argv := slices.Clone(h.r.specs[2].Argv)
	h.r.mu.Unlock()
	if i := slices.Index(argv, "--resume"); i < 0 || argv[i+1] != first {
		t.Fatalf("must resume %q: %v", first, argv)
	}
	_, hf := handoffOf(t, h, h.runs(th.ID)[2].HandoffItemID)
	if hf.Strategy != agent.HandoffDelta || !strings.Contains(hf.Text, "app.go") {
		t.Fatalf("handoff: %+v", hf)
	}
	if _, ok := h.thread(th.ID).Natives.Find(agent.KindClaude, "hub:acct_c1"); ok {
		t.Fatal("the resumed session is still kept as another's")
	}
}

// A session on a teammate's account is never resumed on the owner's.
func TestSavedSessionKeepsPayersApart(t *testing.T) {
	n := agent.NativeList("").With(agent.NativeSession{Agent: agent.KindClaude, Account: "hub:acct_v", ID: "theirs", Opened: true, LastRun: 9, Payer: "vel"}).
		With(agent.NativeSession{Agent: agent.KindClaude, Account: "hub:acct_a", ID: "mine", Opened: true, LastRun: 3})
	if s, ok := savedSession(n, agent.KindClaude, "hub:acct_b", ""); !ok || s.ID != "mine" {
		t.Fatalf("owner: %+v", s)
	}
	if s, ok := savedSession(n, agent.KindClaude, "hub:acct_v", "vel"); !ok || s.ID != "theirs" {
		t.Fatalf("teammate: %+v", s)
	}
	if _, ok := savedSession(n, agent.KindClaude, "hub:acct_w", "vel"); ok {
		t.Fatal("another account of the teammate's found a session")
	}
}

// An engine whose catch-up never arrived, left again and returned to, still
// gets everything it missed.
func TestUndeliveredDeltaSurvivesAnotherSwitch(t *testing.T) {
	h := switchHarness(t)
	var mute atomic.Bool
	th := h.create(openingAgent(&mute))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "rename main.go to app.go")
	h.waitIdle(th.ID, 2)
	chooseAgent(h, th.ID, agent.KindClaude, "")
	closeOld(t, h, th.ID, 2)
	mute.Store(true)
	h.send(th.ID, "lost")
	waitFor(t, "written", func() bool { return len(userLines(h, th.ID)) == 3 })
	h.r.exit(th.ID, "crash", 1)
	waitFor(t, "failed", func() bool { rs := h.runs(th.ID); return len(rs) == 3 && !rs[2].Status.Active() })
	mute.Store(false)
	chooseAgent(h, th.ID, kindOther, "")
	h.send(th.ID, "four")
	h.waitIdle(th.ID, 4)
	if s, _ := h.thread(th.ID).Natives.Find(agent.KindClaude, ""); s.LastRun != 1 {
		t.Fatalf("Claude followed the chat only to run 1: %+v", s)
	}
}

func TestDigestKeepsWhatWasSaidWhileWorkingAndAnswered(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "build the shop")
	h.waitIdle(th.ID, 1)
	run := h.runs(th.ID)[0]
	steer, _ := marshal(agent.UserMessage{Text: "USE-PESOS", Intent: agent.IntentSteer, Sender: agent.Sender{Kind: agent.OriginHuman}})
	q, _ := marshal(agent.Question{RequestID: "x", Questions: []agent.QuestionSpec{{Question: "Which database?"}}, Answers: map[string]string{"Which database?": "POSTGRES-ONLY"}})
	a, err := h.m.actorForID(context.Background(), alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	b := a.newBatch()
	b.putItem(agent.Item{ID: "s1", ThreadID: th.ID, RunID: run.ID, Pos: b.managerPos(), Type: agent.ItemUserMessage, Status: agent.ItemCompleted, Payload: steer})
	b.putItem(agent.Item{ID: "q1", ThreadID: th.ID, RunID: run.ID, Pos: b.managerPos(), Type: agent.ItemQuestion, Status: agent.ItemCompleted, Payload: q})
	if err := a.commit(b); err != nil {
		t.Fatal(err)
	}
	d, err := a.newBatch().digestLines(0, 1)
	if err != nil || !strings.Contains(d, "build the shop") || !strings.Contains(d, "USE-PESOS") || !strings.Contains(d, "POSTGRES-ONLY") {
		t.Fatalf("%v %s", err, d)
	}
}

func TestTrimDigestAgainAndAgain(t *testing.T) {
	d := ""
	for i := 1; i <= 400; i++ {
		d = trimDigest(d+fmt.Sprintf("Run %d (Claude): asked %q; answered \"ok\"\n", i, strings.Repeat("é", 150)), DigestMax)
		if len(d) > DigestMax {
			t.Fatalf("run %d: %d bytes", i, len(d))
		}
	}
	if !strings.HasPrefix(d, "Run 1 ") || !strings.Contains(d, "Run 400 ") || strings.Count(d, digestGap) != 1 || strings.ToValidUTF8(d, "") != d {
		t.Fatalf("beginning, one gap, end: %q … %q", d[:80], d[len(d)-80:])
	}
	// The gap names exactly the runs that are not there.
	var first, last int
	if _, err := fmt.Sscanf(d[strings.Index(d, digestGap):], digestGap+": runs %d to %d.", &first, &last); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{first - 1, last + 1} {
		if !strings.Contains(d, fmt.Sprintf("Run %d ", n)) {
			t.Errorf("run %d is neither kept nor said to be left out", n)
		}
	}
	for _, n := range []int{first, last} {
		if strings.Contains(d, fmt.Sprintf("Run %d ", n)) {
			t.Errorf("run %d is kept and said to be left out", n)
		}
	}
}

// The handoff grows with the window the same model reported elsewhere.
func TestHandoffScalesWithTheWindow(t *testing.T) {
	h := rotationHarness(t)
	var tokens atomic.Int64
	tokens.Store(1000)
	known := h.create(usageAgent(openingAgent(nil), &tokens))
	h.send(known.ID, "hi")
	h.waitIdle(known.ID, 1)
	th := h.create(openingAgent(nil))
	for i := 1; i <= 8; i++ {
		h.send(th.ID, fmt.Sprintf("big %d %s", i, strings.Repeat("abcdefgh ", 1700)))
		h.waitIdle(th.ID, i)
	}
	a, err := h.m.actorForID(context.Background(), alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w := a.newBatch().targetWindow(); w != 1_000_000 {
		t.Fatalf("window %d", w)
	}
	if ho.CapFor(0) != 16_000 || ho.CapFor(200_000) != 20_000 || ho.CapFor(1_000_000) != 48_000 {
		t.Fatal(ho.CapFor(0), ho.CapFor(200_000), ho.CapFor(1_000_000))
	}
}

func TestHandoffDigestInsideBudgetAndKeepsTheStart(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	for i := 1; i <= 60; i++ {
		txt := fmt.Sprintf("message %d %s", i, strings.Repeat("é words ", 60))
		if i == 1 {
			txt = "ORIGINAL-GOAL " + txt
		}
		if i > 55 {
			txt = fmt.Sprintf("big %d %s", i, strings.Repeat("abcdefgh ", 1700))
		}
		h.send(th.ID, txt)
		h.waitIdle(th.ID, i)
	}
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "now")
	h.waitIdle(th.ID, 61)
	_, hf := handoffOf(t, h, h.runs(th.ID)[60].HandoffItemID)
	t.Logf("bytes %d (cap %d), digest %d bytes, starts %q", len(hf.Text), 4*ho.DefaultCapTokens, len(h.thread(th.ID).Digest), h.thread(th.ID).Digest[:60])
	if len(hf.Text) > 4*ho.DefaultCapTokens {
		t.Error("G1: over the cap")
	}
	if !strings.Contains(hf.Text, "ORIGINAL-GOAL") {
		t.Error("G2: the chat's first request is gone")
	}
	if !strings.Contains(hf.Text, "message 5 ") && strings.Contains(hf.Text, "runs 1 to 56") {
		t.Error("G3: claims to cover runs 1 to 56, does not")
	}
}

func TestHandoffLongChatKeepsTheStart(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	for i := 1; i <= 120; i++ {
		txt := fmt.Sprintf("message %d %s", i, strings.Repeat("words ", 60))
		if i == 1 {
			txt = "ORIGINAL-GOAL " + txt
		}
		h.send(th.ID, txt)
		h.waitIdle(th.ID, i)
	}
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "now")
	h.waitIdle(th.ID, 121)
	_, hf := handoffOf(t, h, h.runs(th.ID)[120].HandoffItemID)
	i := strings.Index(hf.Text, "Run ")
	t.Logf("header %q first digest run %q", hf.Text[:75], hf.Text[i:i+10])
	if !strings.Contains(hf.Text, "ORIGINAL-GOAL") {
		t.Error("first request gone, header still says runs 1 to N")
	}
}
