package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

var bg = context.Background()

func userMessage(t *testing.T, it agent.Item) agent.UserMessage {
	t.Helper()
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil {
		t.Fatal(err)
	}
	return um
}

func respond(req agent.Request, decision string) agent.ClientCommand {
	return agent.ClientCommand{Type: agent.CmdRequestRespond, RequestID: req.ID, Decision: decision}
}

// recordingIndex is the position of the first host line of the given kind.
func recordingIndex(t *testing.T, name, kind string) int {
	t.Helper()
	for i, r := range loadRecording(t, name) {
		if r.Dir == "in" && hubKind(r.Line) == kind {
			return i
		}
	}
	t.Fatalf("%s has no host line %s", name, kind)
	return 0
}

// waitPlayerAt waits until the agent has played everything before recording
// line idx and is waiting for that host line.
func (h *harness) waitPlayerAt(p *player, idx int) {
	h.t.Helper()
	waitFor(h.t, fmt.Sprintf("the agent to reach recording line %d", idx), func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return p.pos == idx
	})
}

func (h *harness) noMisses(p *player) {
	h.t.Helper()
	if m := h.misses(p); len(m) > 0 {
		h.t.Fatalf("the manager wrote what the recording does not expect: %v", m)
	}
}

func TestPlainTurnFromRecording(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	if th.Status != agent.ThreadIdle || th.PermMode != agent.ModeAuto || th.NativeSessionID == "" || th.Owner != "alice" {
		t.Fatalf("created thread: %+v", th)
	}
	ack := h.send(th.ID, "Use the Bash tool to run exactly `ls`")
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	h.checkGolden("01-plain-tool", th.ID)

	run := h.runs(th.ID)[0]
	if run.ID != ack.RunID || run.Ordinal != 1 || run.Status != agent.RunCompleted || run.StartedAt == 0 || run.CompletedAt == 0 {
		t.Errorf("run: %+v", run)
	}
	um := userMessage(t, h.item(ack.ItemID))
	if um.Intent != agent.IntentTurn || um.Sender.Kind != "human" || um.Sender.Login != "alice" {
		t.Errorf("user message: %+v", um)
	}
	var last agent.AssistantMessage
	for _, it := range h.items(th.ID) {
		if it.Type == agent.ItemAssistantMessage {
			if err := json.Unmarshal(it.Payload, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !last.Final {
		t.Error("the turn's closing answer is not marked final")
	}
	got := h.thread(th.ID)
	if want := []rune(last.Text); got.LastLine != string(want[:min(len(want), maxLastLine)]) || got.LastLine == "" {
		t.Errorf("last line %q, closing answer %q", got.LastLine, last.Text)
	}
	// The recording's agent reports "default" (supervised) at init. That is
	// the mode its process runs at, never the owner's setting, which stays as
	// created.
	if got.ActiveRunID != "" || !got.NativeOpened || got.QueuedCount != 0 || got.PermMode != agent.ModeAuto {
		t.Errorf("thread after the turn: %+v", got)
	}

	// Status and phase follow real signals only (03 section 3.4): the
	// runner being prepared, the process launched, initialize answered, the
	// turn taken, the first "requesting", the first output, the result.
	var states []string
	for _, ev := range h.events(th.ID) {
		if ev.Kind != agent.EventThread {
			continue
		}
		var got agent.Thread
		_ = json.Unmarshal(ev.Payload, &got)
		if s := string(got.Status) + "/" + got.Phase; len(states) == 0 || states[len(states)-1] != s {
			states = append(states, s)
		}
	}
	want := "[idle/ starting/preparing starting/launching starting/tools running/tools running/connecting running/ idle/]"
	if fmt.Sprint(states) != want {
		t.Errorf("status/phase sequence\n got %v\nwant %s", states, want)
	}

	// The initialize line went first, then the turn; both are acknowledged.
	msgID := msgOfItem(th.ID, ack.ItemID)
	writes := h.r.writeIDs(th.ID)
	if len(writes) != 2 || writes[1] != msgID {
		t.Fatalf("writes: %v", writes)
	}
	rows := h.outboxByID(th.ID)
	if r := rows[writes[0]]; r.Kind != kindInit || r.Proc != "run1.1" || r.State != store.OutboxSent {
		t.Errorf("init row: %+v", r)
	}
	if r := rows[msgID]; r.Kind != kindTurn || r.State != store.OutboxSent || r.SentSeq <= rows[writes[0]].SentSeq {
		t.Errorf("turn row: %+v", r)
	}
	h.r.mu.Lock()
	specs, ensured := slices.Clone(h.r.specs), h.r.ensured
	h.r.mu.Unlock()
	if len(specs) != 1 || ensured != 1 {
		t.Fatalf("starts: %d specs, %d EnsureBinary", len(specs), ensured)
	}
	argv := strings.Join(specs[0].Argv, " ")
	if !strings.Contains(argv, "--session-id "+th.NativeSessionID) || !strings.Contains(argv, "--permission-mode auto") ||
		strings.Contains(argv, "--allow-dangerously-skip-permissions") {
		t.Errorf("argv: %s", argv)
	}
	// Every event carries a whole entity of its kind.
	for _, ev := range h.events(th.ID) {
		var probe map[string]any
		if err := json.Unmarshal(ev.Payload, &probe); err != nil || probe["id"] == nil {
			t.Errorf("event %d (%s): payload %s", ev.Seq, ev.Kind, ev.Payload)
		}
	}
}

func TestApprovalAllowedAndDenied(t *testing.T) {
	for _, tc := range []struct{ name, decision, action string }{
		{"02-approve", agent.DecideAllow, "request.allow"},
		{"03-deny", agent.DecideDeny, "request.deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			p := newPlayer(t, tc.name)
			th := h.create(p)
			h.send(th.ID, "Use the Bash tool to run exactly: touch d.txt")
			req := h.pendingRequest(th.ID)
			waitFor(t, "the thread to wait", func() bool {
				got := h.thread(th.ID)
				return got.Status == agent.ThreadWaiting && got.PendingRequestID == req.ID
			})
			cmd := respond(req, tc.decision)
			if tc.decision == agent.DecideDeny {
				cmd.Feedback, _ = hostAnswer(t, tc.name)
			}
			h.mustDo(alice, cmd)
			h.waitIdle(th.ID, 1)
			h.noMisses(p)
			h.checkGolden(tc.name, th.ID)

			stored, err := h.st.GetRequest(bg, req.ID)
			if err != nil {
				t.Fatal(err)
			}
			var ans agent.Response
			_ = json.Unmarshal(stored.Answer, &ans)
			if stored.Status != agent.ReqResolved || stored.AnsweredBy != "alice" || ans.By != "alice" || ans.Decision != tc.decision {
				t.Errorf("request: %+v answer %+v", stored, ans)
			}
			row := h.outboxByID(th.ID)["resp:"+req.ID]
			if row.Kind != kindRespond || row.RequestID != req.ID || row.State != store.OutboxSent {
				t.Errorf("answer row: %+v", row)
			}
			audit, err := h.st.ListAudit(bg, store.AuditFilter{ThreadID: th.ID})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(audit, func(e store.AuditEntry) bool {
				return e.Action == tc.action && e.Actor == "alice" && e.Target == req.ID && e.Outcome == "ok"
			}) {
				t.Errorf("no audit entry %s in %+v", tc.action, audit)
			}
		})
	}
}

func TestQuestionAnsweredByAnyCallerOfTheThread(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "07-question")
	th := h.create(p)
	h.send(th.ID, "Use the AskUserQuestion tool")
	req := h.pendingRequest(th.ID)
	if req.Kind != agent.ReqQuestion {
		t.Fatalf("request kind %s", req.Kind)
	}
	_, answers := hostAnswer(t, "07-question")
	// A worker machine may not approve, but a genuine question is not an
	// approval (12 T6).
	h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdRequestRespond, RequestID: req.ID, Answers: answers})
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	h.checkGolden("07-question", th.ID)
}

func TestForbiddenApprovalWritesNothing(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	audit := func() int {
		es, err := h.st.ListAudit(bg, store.AuditFilter{ThreadID: th.ID})
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	// requestEvents counts the events that announce a version of the request.
	requestEvents := func() int {
		n := 0
		for _, ev := range h.events(th.ID) {
			if ev.Kind == agent.EventRequest {
				n++
			}
		}
		return n
	}
	rows, audits, reqEvents := len(h.outbox(th.ID)), audit(), requestEvents()

	refused := respond(req, agent.DecideAllow)
	refused.ClientID = "c-worker"
	ack := h.do(aliceWorker, refused)
	if ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("worker approval: %+v", ack)
	}
	stored, _ := h.st.GetRequest(bg, req.ID)
	if stored.AnsweredBy != "" || len(stored.Answer) != 0 || len(h.outbox(th.ID)) != rows || audit() != audits || requestEvents() != reqEvents {
		t.Fatalf("a refused approval wrote something: request %+v", stored)
	}
	// Its only record is its receipt, so a retry gets the same refusal.
	rc, found, err := h.st.GetReceipt(bg, "alice", "c-worker")
	var first agent.Ack
	if err != nil || !found || json.Unmarshal(rc.ResultJSON, &first) != nil || first != ack {
		t.Fatalf("receipt of the refusal: %+v %v %v", rc, found, err)
	}
	if again := h.do(aliceWorker, refused); again != ack {
		t.Fatalf("retry of a refused command: %+v", again)
	}
	h.mustDo(alice, respond(req, agent.DecideAllow))
	h.waitIdle(th.ID, 1)
}

func TestAlreadyAnsweredAndRepeatedAnswer(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	first := respond(req, agent.DecideAllow)
	first.ClientID = "c-first"
	ack1 := h.mustDo(alice, first)
	h.waitIdle(th.ID, 1)

	ack := h.do(admin, respond(req, agent.DecideDeny))
	if ack.OK || ack.Code != CodeAlreadyAnswered || ack.By != "alice" {
		t.Fatalf("second answer: %+v", ack)
	}
	// The same command again is answered from its receipt, not decided anew.
	if again := h.do(alice, first); again != ack1 {
		t.Fatalf("repeat: %+v, first: %+v", again, ack1)
	}
	n := 0
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindRespond {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d answer rows", n)
	}
}

func TestReceipts(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	cmd := agent.ClientCommand{Type: agent.CmdMessageSend, ClientID: "c-fixed", ThreadID: th.ID, Text: "ls please"}
	ack1 := h.mustDo(alice, cmd)
	h.waitIdle(th.ID, 1)
	rows, writes := len(h.outbox(th.ID)), len(h.r.writeIDs(th.ID))

	if ack2 := h.do(alice, cmd); ack2 != ack1 {
		t.Fatalf("repeat answered %+v, first %+v", ack2, ack1)
	}
	changed := cmd
	changed.Text = "something else"
	if ack3 := h.do(alice, changed); ack3.OK || ack3.Code != CodeConflict {
		t.Fatalf("reused clientId: %+v", ack3)
	}
	if len(h.runs(th.ID)) != 1 || len(h.outbox(th.ID)) != rows || len(h.r.writeIDs(th.ID)) != writes {
		t.Fatal("a repeated command did something")
	}
	// Receipts are per person: bob's clientId space is his own, and he does
	// not see alice's thread at all.
	if ack := h.do(bob, cmd); ack.Code != CodeNotFound {
		t.Fatalf("bob: %+v", ack)
	}
}

func TestScopeIsNotFoundForOtherOwners(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	bobs, err := h.m.CreateThread(bg, bob, ThreadSpec{Machine: "m2", Cwd: "/b", Agent: agent.KindClaude})
	if err != nil {
		t.Fatal(err)
	}
	title := "mine now"
	for _, cmd := range []agent.ClientCommand{
		{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "hi"},
		{Type: agent.CmdRunInterrupt, ThreadID: th.ID},
		{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title},
		respond(req, agent.DecideAllow),
		// a permitted thread with another thread's request (12 T2)
		{Type: agent.CmdRequestRespond, ThreadID: bobs.ID, RequestID: req.ID, Decision: agent.DecideAllow},
		{Type: agent.CmdMessageSend, ThreadID: "t-missing", Text: "hi"},
	} {
		if ack := h.do(bob, cmd); ack.OK || ack.Code != CodeNotFound {
			t.Errorf("bob %s: %+v", cmd.Type, ack)
		}
	}
	if _, err := h.m.Subscribe(bg, bob, th.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob subscribe: %v", err)
	}
	// The title is the one alice's first message gave it, not bob's.
	if got := h.thread(th.ID); got.Title != "touch d.txt" || got.PendingRequestID != req.ID {
		t.Fatalf("bob changed alice's thread: %+v", got)
	}
	// An admin sees and may answer.
	sub, err := h.m.Subscribe(bg, admin, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub.Close()
	h.mustDo(admin, respond(req, agent.DecideAllow))
	h.waitIdle(th.ID, 1)
}

func TestQueueThenDrain(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	// Hold the first turn on its way to the agent, so the second message
	// finds a run active.
	gate := h.r.addHook(&writeHook{
		match:     func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" },
		beforeLog: make(chan struct{}), once: true,
	})
	a1 := h.send(th.ID, "first")
	<-gate.reached
	a2 := h.send(th.ID, "second")

	var r2 agent.Run
	for _, r := range h.runs(th.ID) {
		if r.ID == a2.RunID {
			r2 = r
		}
	}
	if r2.Status != agent.RunQueued || r2.QueuePos != 1 || r2.Ordinal != 2 {
		t.Fatalf("second run: %+v", r2)
	}
	if um := userMessage(t, h.item(a2.ItemID)); um.Intent != agent.IntentQueued {
		t.Fatalf("queued message: %+v", um)
	}
	if got := h.thread(th.ID); got.QueuedCount != 1 || got.ActiveRunID != a1.RunID {
		t.Fatalf("thread: %+v", got)
	}
	if _, ok := h.outboxByID(th.ID)[msgOfItem(th.ID, a2.ItemID)]; ok {
		t.Fatal("a queued run has a line for the agent before it starts")
	}
	close(gate.beforeLog)
	h.waitIdle(th.ID, 2)
	h.noMisses(p)
	for _, r := range h.runs(th.ID) {
		if r.Status != agent.RunCompleted {
			t.Errorf("run %d: %s", r.Ordinal, r.Status)
		}
	}
	if got := h.thread(th.ID); got.QueuedCount != 0 {
		t.Errorf("queued count %d", got.QueuedCount)
	}
	writes := h.r.writeIDs(th.ID)
	if len(writes) != 3 || writes[1] != msgOfItem(th.ID, a1.ItemID) || writes[2] != msgOfItem(th.ID, a2.ItemID) {
		t.Fatalf("writes: %v", writes)
	}
	// The second run starts in the batch that ends the first: no idle thread
	// is ever committed between them.
	var ended bool
	for _, ev := range h.events(th.ID) {
		switch ev.Kind {
		case agent.EventRun:
			var r agent.Run
			_ = json.Unmarshal(ev.Payload, &r)
			if r.ID == a1.RunID && r.Status == agent.RunCompleted {
				ended = true
			}
			if r.ID == a2.RunID && r.Status == agent.RunStarting {
				if !ended {
					t.Fatal("the second run started before the first ended")
				}
				return
			}
		case agent.EventThread:
			var got agent.Thread
			_ = json.Unmarshal(ev.Payload, &got)
			if ended && got.Status == agent.ThreadIdle {
				t.Fatal("an idle thread was committed between the two runs")
			}
		}
	}
	t.Fatal("no event started the second run")
}

func TestSteerDelivered(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "05-steer")
	th := h.create(p)
	a1 := h.send(th.ID, "sleep 8, then tell me a color")
	h.waitPlayerAt(p, recordingIndex(t, "05-steer", "user/next"))
	ack := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Mode: agent.SendSteer, Text: "Steer: PURPLE"})
	if ack.RunID != a1.RunID {
		t.Fatalf("steer went to run %s, active is %s", ack.RunID, a1.RunID)
	}
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	h.checkGolden("05-steer", th.ID)
	it := h.item(ack.ItemID)
	um := userMessage(t, it)
	if um.Intent != agent.IntentSteer || um.Steer != agent.SteerDelivered || it.RunID != a1.RunID || it.Status != agent.ItemCompleted {
		t.Errorf("steer item: %+v %+v", it, um)
	}
	if row := h.outboxByID(th.ID)[msgOfItem(th.ID, ack.ItemID)]; row.Kind != kindSteer || row.State != store.OutboxSent {
		t.Errorf("steer row: %+v", row)
	}
}

func TestInterrupt(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "04-interrupt")
	th := h.create(p)
	a1 := h.send(th.ID, "sleep 40")
	h.waitPlayerAt(p, recordingIndex(t, "04-interrupt", "control_request/interrupt"))
	ack := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID})
	if ack.RunID != a1.RunID {
		t.Fatalf("interrupt ack: %+v", ack)
	}
	waitFor(t, "the run to end interrupted", func() bool {
		rs := h.runs(th.ID)
		return rs[0].Status == agent.RunInterrupted && h.thread(th.ID).Status == agent.ThreadIdle
	})
	var in agent.Interrupt
	if err := json.Unmarshal(h.item(ack.ItemID).Payload, &in); err != nil || in.By != "alice" {
		t.Errorf("interrupt item: %+v %v", in, err)
	}
	stopping := slices.ContainsFunc(h.events(th.ID), func(ev agent.Event) bool {
		var got agent.Thread
		return ev.Kind == agent.EventThread && json.Unmarshal(ev.Payload, &got) == nil && got.Status == agent.ThreadStopping
	})
	if !stopping {
		t.Error("the thread never showed stopping")
	}
	// With no run active, a stop does nothing and says so with ok.
	rows, evs := len(h.outbox(th.ID)), len(h.events(th.ID))
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID})
	if len(h.outbox(th.ID)) != rows || len(h.events(th.ID)) != evs {
		t.Error("an interrupt with no active run wrote something")
	}
	// The process stays alive; the next message runs in it.
	h.send(th.ID, "Say the single word: alive")
	h.waitIdle(th.ID, 2)
	h.noMisses(p)
	h.checkGolden("04-interrupt", th.ID)
	if rs := h.runs(th.ID); rs[1].Status != agent.RunCompleted {
		t.Errorf("second run: %s", rs[1].Status)
	}
}

// approveScenario runs recording 02 to the end, optionally restarting the hub
// (a new Manager on the same store and runner) while the request is open.
func approveScenario(t *testing.T, restart bool) (*harness, agent.Thread, agent.Request, []string) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	var before []string
	if restart {
		h.m.Close()
		before = h.r.writeIDs(th.ID)
		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
	}
	h.mustDo(alice, respond(req, agent.DecideAllow))
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	return h, th, req, before
}

func TestRestartMidTurn(t *testing.T) {
	plain, pth, _, _ := approveScenario(t, false)
	h, th, req, before := approveScenario(t, true)
	h.checkGolden("02-approve", th.ID)

	// The restarted hub wrote only the answer: nothing already sent was sent
	// again, and the runner log holds every hub line once.
	after := h.r.writeIDs(th.ID)
	if got := after[len(before):]; len(got) != 1 || got[0] != "resp:"+req.ID {
		t.Fatalf("writes after the restart: %v", got)
	}
	seen := map[string]int{}
	for _, l := range h.r.logOf(th.ID) {
		if l.ID != "" {
			seen[l.ID]++
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("hub line %s logged %d times", id, n)
		}
	}
	// Same stored state as without the restart, and no line was committed
	// twice (the same number of events).
	norm := func(h *harness, id string) string {
		th := h.thread(id)
		th.LastSeq, th.UpdatedAt = 0, 0
		var reqs []agent.Request
		for _, it := range h.items(id) {
			if it.Type == agent.ItemApproval {
				var a agent.Approval
				_ = json.Unmarshal(it.Payload, &a)
				r, _ := h.st.GetRequest(bg, a.RequestID)
				reqs = append(reqs, r)
			}
		}
		b, _ := json.Marshal(struct {
			T agent.Thread
			R []agent.Run
			I []agent.Item
			Q []agent.Request
		}{th, h.runs(id), h.items(id), reqs})
		return strings.ReplaceAll(string(b), id, "T")
	}
	if a, b := norm(plain, pth.ID), norm(h, th.ID); a != b {
		t.Fatalf("state after a restart differs\nplain:   %s\nrestart: %s", a, b)
	}
	if a, b := len(plain.events(pth.ID)), len(h.events(th.ID)); a != b {
		t.Fatalf("%d events without a restart, %d with one", a, b)
	}
}

func TestRestartResendsPendingRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		logged bool
	}{{"never logged", false}, {"logged, ack lost", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			p := newPlayer(t, "01-plain-tool")
			th := h.create(p)
			hook := &writeHook{match: func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" }, once: true}
			if tc.logged {
				hook.afterLog = make(chan struct{})
			} else {
				hook.beforeLog = make(chan struct{})
			}
			h.r.addHook(hook)
			ack := h.send(th.ID, "ls")
			msgID := msgOfItem(th.ID, ack.ItemID)
			<-hook.reached
			if tc.logged {
				waitFor(t, "the line in the log", func() bool {
					return slices.ContainsFunc(h.r.logOf(th.ID), func(l runner.Line) bool { return l.ID == msgID })
				})
			}
			h.m.Close() // the write in progress is abandoned
			h.m = h.newManager()
			if err := h.m.Resume(bg); err != nil {
				t.Fatal(err)
			}
			h.waitIdle(th.ID, 1)
			h.noMisses(p)
			h.checkGolden("01-plain-tool", th.ID)
			n := 0
			for _, l := range h.r.logOf(th.ID) {
				if l.ID == msgID {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("the turn is logged %d times", n)
			}
			if row := h.outboxByID(th.ID)[msgID]; row.State != store.OutboxSent {
				t.Fatalf("turn row: %+v", row)
			}
		})
	}
}

func TestProcessExitMidTurn(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	a1 := h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	// The answer is logged by the runner, then the agent dies before it is
	// written to its stdin.
	gate := h.r.addHook(&writeHook{
		match:     func(id string, _ json.RawMessage) bool { return id == "resp:"+req.ID },
		beforeLog: make(chan struct{}), dieBeforeWr: true, once: true,
	})
	h.mustDo(alice, respond(req, agent.DecideAllow))
	<-gate.reached
	model := "sonnet"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &model})
	var setRow store.OutboxEntry
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindSet {
			setRow = r
		}
	}
	if setRow.ID == "" || setRow.State != store.OutboxPending {
		t.Fatalf("set row: %+v", setRow)
	}
	close(gate.beforeLog)

	waitFor(t, "the run to fail", func() bool {
		rs := h.runs(th.ID)
		return rs[0].Status == agent.RunFailed && h.thread(th.ID).Status == agent.ThreadFailed
	})
	waitFor(t, "the outbox to settle", func() bool {
		rows := h.outboxByID(th.ID)
		return rows["resp:"+req.ID].State == store.OutboxUnknown && rows[setRow.ID].State == store.OutboxUndeliverable
	})
	run := h.runs(th.ID)[0]
	if run.ID != a1.RunID || run.Failure == nil || run.Failure.Class != agent.FailAgentExit {
		t.Errorf("run: %+v", run)
	}
	stored, _ := h.st.GetRequest(bg, req.ID)
	if stored.Status != agent.ReqCancelled {
		t.Errorf("request: %s", stored.Status)
	}
	for _, id := range []string{"resp:" + req.ID, setRow.ID} {
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "undelivered", id)); err != nil {
			t.Errorf("no notice for %s: %v", id, err)
		}
	}
	if got := h.thread(th.ID); got.Model == model || got.ActiveRunID != "" || got.PendingRequestID != "" {
		t.Errorf("thread: %+v", got)
	}
	n := 0
	for _, l := range h.r.logOf(th.ID) {
		if l.ID == "resp:"+req.ID {
			n++
		}
		if l.ID == setRow.ID {
			t.Error("the settings change reached the runner after its process ended")
		}
	}
	if n != 1 {
		t.Errorf("the unknown answer is logged %d times: it must never be re-sent", n)
	}
}

func TestPermissionModeRefusedOrUnverified(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	var reply atomic.Int32
	agentFn := scriptFunc(func(line json.RawMessage) []json.RawMessage {
		if hubKind(line) != "control_request/set_permission_mode" {
			return p.onHub(line)
		}
		var m struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		resp := map[string]any{"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}
		switch reply.Load() {
		case 0:
			resp = map[string]any{"subtype": "error", "request_id": m.RequestID, "error": "not allowed here"}
		case 2:
			resp["response"] = map[string]any{"mode": "acceptEdits"}
		}
		return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": resp})}
	})
	// The thread is set to supervised, the mode the recording's agent reports
	// at init: what the agent reports is never stored as the setting, so the
	// setting is chosen here.
	th, err := h.m.CreateThread(bg, alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude, PermMode: agent.ModeSupervised})
	if err != nil {
		t.Fatal(err)
	}
	h.r.setScript(th.ID, agentFn)
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)
	if got := h.thread(th.ID).PermMode; got != agent.ModeSupervised {
		t.Fatalf("mode after init: %s", got)
	}
	mode := agent.ModeAcceptEdits
	set := agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &mode}
	if ack := h.do(aliceWorker, set); ack.Code != CodeForbidden {
		t.Fatalf("a worker raised the mode: %+v", ack)
	}
	lastSetRow := func() string {
		id := ""
		for _, r := range h.outbox(th.ID) {
			if r.Kind == kindSet {
				id = r.ID
			}
		}
		return id
	}
	for _, k := range []int32{0, 1} {
		reply.Store(k)
		h.mustDo(alice, set)
		row := lastSetRow()
		waitFor(t, "a notice for the refused change", func() bool {
			_, err := h.st.GetItem(bg, noticeID(th.ID, "control", row))
			return err == nil
		})
		if got := h.thread(th.ID).PermMode; got != agent.ModeSupervised {
			t.Fatalf("case %d: stored mode changed to %s", k, got)
		}
		if k == 0 && len(h.r.stopsOf()) != 0 {
			t.Fatalf("a refused raise stopped the process: %v", h.r.stopsOf())
		}
	}
	// A yes that names no mode may have raised the process above the setting
	// it keeps, so that process is stopped (mode.go). The confirmed change
	// below is made to the next one.
	waitFor(t, "the unverified process stopped", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 2)
	reply.Store(2)
	h.mustDo(alice, set)
	waitFor(t, "the confirmed mode", func() bool { return h.thread(th.ID).PermMode == agent.ModeAcceptEdits })
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "control", lastSetRow())); err == nil {
		t.Fatal("a confirmed change produced a notice")
	}
}

func TestSteerRequeuedWhenTurnEndsFirst(t *testing.T) {
	agentFn := scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			Priority  string `json:"priority"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		switch {
		case m.Type == "control_request":
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": map[string]any{"model": "claude-sonnet-x"}}})}
		case m.Type == "user" && m.Priority == "":
			return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
		}
		return nil // a steer is never taken
	})
	result := func(h *harness, th agent.Thread, run agent.Run) {
		h.r.emit(th.ID, jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done",
			"user_message_uuid": msgOfItem(th.ID, run.UserItemID)}))
	}
	running := func(h *harness, th agent.Thread, n int) agent.Run {
		var run agent.Run
		waitFor(t, fmt.Sprintf("run %d running", n), func() bool {
			rs := h.runs(th.ID)
			if len(rs) < n {
				return false
			}
			run = rs[n-1]
			return run.Status == agent.RunRunning
		})
		return run
	}
	steer := func(h *harness, th agent.Thread) agent.Ack {
		return h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Mode: agent.SendSteer, Text: "also do this"})
	}

	t.Run("never sent: becomes the next run", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(agentFn)
		h.send(th.ID, "work")
		run1 := running(h, th, 1)
		// Hold a settings change on its way, so the steer waits behind it.
		gate := h.r.addHook(&writeHook{
			match:     func(_ string, line json.RawMessage) bool { return hubKind(line) == "control_request/set_model" },
			beforeLog: make(chan struct{}), once: true,
		})
		model := "sonnet"
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &model})
		<-gate.reached
		sack := steer(h, th)
		result(h, th, run1)
		waitFor(t, "the steer requeued", func() bool {
			return userMessage(t, h.item(sack.ItemID)).Steer == agent.SteerRequeued
		})
		close(gate.beforeLog)
		run2 := running(h, th, 2)
		if um := userMessage(t, h.item(run2.UserItemID)); um.Text != "also do this" || um.Intent != agent.IntentQueued {
			t.Fatalf("requeued run's message: %+v", um)
		}
		result(h, th, run2)
		h.waitIdle(th.ID, 2)
		waitFor(t, "the steer row settled", func() bool {
			return h.outboxByID(th.ID)[msgOfItem(th.ID, sack.ItemID)].State == store.OutboxUndeliverable
		})
		if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, sack.ItemID)) {
			t.Fatal("the requeued steer was also sent as a steer")
		}
	})

	t.Run("already with the agent: the person is told", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(agentFn)
		h.send(th.ID, "work")
		run1 := running(h, th, 1)
		sack := steer(h, th)
		waitFor(t, "the steer written", func() bool {
			return h.outboxByID(th.ID)[msgOfItem(th.ID, sack.ItemID)].State == store.OutboxSent
		})
		result(h, th, run1)
		h.waitIdle(th.ID, 1)
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "steer", msgOfItem(th.ID, sack.ItemID))); err != nil {
			t.Fatalf("no notice: %v", err)
		}
		if um := userMessage(t, h.item(sack.ItemID)); um.Steer != agent.SteerPending {
			t.Fatalf("steer state %s", um.Steer)
		}
	})
}

func TestDetachAndReattach(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)
	h.r.mu.Lock()
	attaches := len(h.r.attaches)
	h.r.failAtt = 2
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)

	before := h.thread(th.ID).LastSeq
	// offline lists the Offline flag of every thread event since the break.
	offline := func() []bool {
		var out []bool
		for _, ev := range h.events(th.ID) {
			if ev.Kind == agent.EventThread && ev.Seq > before {
				var got agent.Thread
				_ = json.Unmarshal(ev.Payload, &got)
				out = append(out, got.Offline)
			}
		}
		return out
	}
	waitFor(t, "a successful reattach", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return len(h.r.attaches) == attaches+3
	})
	var flags string
	defer func() {
		if t.Failed() {
			t.Logf("Offline flags of the thread events since the break: %s", flags)
		}
	}()
	waitFor(t, "the thread offline, then online again", func() bool {
		flags = fmt.Sprint(offline())
		return flags == "[true false]"
	})
	h.r.mu.Lock()
	after, gens := h.r.attaches[len(h.r.attaches)-1], slices.Clone(h.r.gens)
	h.r.mu.Unlock()
	if after == 0 {
		t.Error("the reattach replayed the whole log instead of continuing")
	}
	for i := 1; i < len(gens); i++ {
		if gens[i] <= gens[i-1] {
			t.Errorf("attach generations do not rise: %v", gens)
		}
	}
	h.send(th.ID, "ls again")
	h.waitIdle(th.ID, 2)
	h.noMisses(p)
}

// failingStore fails the first batch that would advance runner_seq to or
// past failAt.
type failingStore struct {
	store.Store
	failAt int64
	mu     sync.Mutex
	failed bool
}

func (f *failingStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	f.mu.Lock()
	fail := !f.failed && b.AdvanceRunnerSeq != nil && *b.AdvanceRunnerSeq >= f.failAt
	if fail {
		f.failed = true
	}
	f.mu.Unlock()
	if fail {
		return nil, errors.New("disk full")
	}
	return f.Store.CommitBatch(ctx, threadID, b)
}

func TestCommitFailureStopsAndRecovers(t *testing.T) {
	h := newHarness(t)
	fs := &failingStore{Store: h.mem, failAt: 12}
	h.st = fs
	h.m.Close()
	h.m = h.newManager()
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	h.send(th.ID, "ls")
	waitFor(t, "the failure recorded", func() bool {
		got := h.thread(th.ID)
		return got.Status == agent.ThreadFailed && strings.Contains(got.LastError, "could not save")
	})
	got := h.thread(th.ID)
	if got.RunnerSeq >= fs.failAt {
		t.Fatalf("a line at or after the failed one was applied: runner_seq %d", got.RunnerSeq)
	}
	if !slices.ContainsFunc(h.items(th.ID), func(it agent.Item) bool {
		return strings.HasPrefix(it.ID, th.ID+"/notice:store:")
	}) {
		t.Fatal("no notice of the failure")
	}
	// The next use starts a fresh actor that replays from the last
	// committed line: nothing is lost, nothing is applied twice.
	sub, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	h.checkGolden("01-plain-tool", th.ID)
	if w := h.r.writeIDs(th.ID); len(w) != 2 {
		t.Fatalf("writes: %v", w)
	}
}

func TestCreateThread(t *testing.T) {
	h := newHarness(t)
	spec := ThreadSpec{Machine: "m1", Cwd: "/p", Agent: agent.KindClaude, Name: "builder"}
	th, err := h.m.CreateThread(bg, alice, spec)
	if err != nil {
		t.Fatal(err)
	}
	evs := h.events(th.ID)
	if len(evs) != 1 || evs[0].Kind != agent.EventThread || th.LastSeq != evs[0].Seq {
		t.Fatalf("creation events: %+v", evs)
	}
	if _, err := h.m.CreateThread(bg, alice, spec); !errors.Is(err, ErrInvalid) {
		t.Errorf("a second agent named builder: %v", err)
	}
	full := ThreadSpec{Machine: "m1", Cwd: "/p", Agent: agent.KindClaude, PermMode: agent.ModeFull}
	if _, err := h.m.CreateThread(bg, aliceWorker, full); !errors.Is(err, ErrForbidden) {
		t.Errorf("full access from a worker machine: %v", err)
	}
	if _, err := h.m.CreateThread(bg, alice, full); err != nil {
		t.Errorf("full access from an enrolled person: %v", err)
	}
	for _, bad := range []ThreadSpec{
		{Machine: "m1", Cwd: "/p", Agent: "unknown"},
		{Cwd: "/p", Agent: agent.KindClaude},
		{Machine: "m1", Cwd: "/p", Agent: agent.KindClaude, PermMode: "root"},
	} {
		if _, err := h.m.CreateThread(bg, alice, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestExitStartsTheQueuedRunInANewProcess(t *testing.T) {
	h := newHarness(t)
	// An agent that opens every turn and never finishes one on its own.
	agentFn := scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		switch m.Type {
		case "control_request":
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}})}
		case "user":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "sess-1", "permissionMode": "default"}),
			}
		}
		return nil
	})
	th := h.create(agentFn)
	a1 := h.send(th.ID, "first")
	waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
	a2 := h.send(th.ID, "second")
	h.r.exit(th.ID, "killed", 137)

	waitFor(t, "the second run running in a new process", func() bool {
		rs := h.runs(th.ID)
		return len(rs) == 2 && rs[1].Status == agent.RunRunning
	})
	rs := h.runs(th.ID)
	if rs[0].ID != a1.RunID || rs[0].Status != agent.RunFailed || rs[0].Failure.Class != agent.FailAgentExit {
		t.Fatalf("first run: %+v", rs[0])
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	var second fakeWrite
	for _, w := range h.r.writes {
		if w.id == msgOfItem(th.ID, a2.ItemID) {
			second = w
		}
	}
	h.r.mu.Unlock()
	if len(specs) != 2 || !strings.Contains(strings.Join(specs[1].Argv, " "), "--resume sess-1") {
		t.Fatalf("relaunch: %d specs, last %v", len(specs), specs[len(specs)-1].Argv)
	}
	if second.proc != "run1.2" {
		t.Fatalf("the second turn went to process %q", second.proc)
	}
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok",
		"user_message_uuid": msgOfItem(th.ID, a2.ItemID)}))
	h.waitIdle(th.ID, 2)
}
