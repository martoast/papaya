package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/store"
)

// ---- A. receipts are atomic with effects ----

// receiptStore injects the two failures a receipt must survive: a commit that
// fails, and a read that misses a receipt another hub has just stored.
type receiptStore struct {
	store.Store
	failNext atomic.Bool // the next batch carrying a receipt fails
	missNext atomic.Bool // the next GetReceipt reports none
}

func (s *receiptStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if b.Receipt != nil && s.failNext.CompareAndSwap(true, false) {
		return nil, errors.New("disk full")
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

func (s *receiptStore) GetReceipt(ctx context.Context, principal, clientID string) (store.Receipt, bool, error) {
	if s.missNext.CompareAndSwap(true, false) {
		return store.Receipt{}, false, nil
	}
	return s.Store.GetReceipt(ctx, principal, clientID)
}

func storedAck(t *testing.T, h *harness, login, clientID string) (agent.Ack, bool) {
	t.Helper()
	r, found, err := h.mem.GetReceipt(bg, login, clientID)
	if err != nil {
		t.Fatal(err)
	}
	var ack agent.Ack
	if found {
		if err := json.Unmarshal(r.ResultJSON, &ack); err != nil {
			t.Fatal(err)
		}
	}
	return ack, found
}

func TestReceiptIsCommittedWithItsEffects(t *testing.T) {
	h := newHarness(t)
	rs := &receiptStore{Store: h.mem}
	h.st = rs
	h.m.Close()
	h.m = h.newManager()
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	cmd := agent.ClientCommand{Type: agent.CmdMessageSend, ClientID: "c-send", ThreadID: th.ID, Text: "ls"}

	// The batch holding the run, its line and the receipt fails: nothing of
	// it is stored, the receipt included.
	rs.failNext.Store(true)
	if ack := h.do(alice, cmd); ack.OK || ack.Code != CodeBusy {
		t.Fatalf("failed commit: %+v", ack)
	}
	if _, found := storedAck(t, h, "alice", "c-send"); found {
		t.Fatal("a receipt was stored for a command whose effects were not")
	}
	if len(h.runs(th.ID)) != 0 || len(h.outbox(th.ID)) != 0 {
		t.Fatal("a failed batch left a run or an outbox row")
	}
	// So the retry is carried out, not answered from a receipt.
	ack := h.mustDo(alice, cmd)
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	if got, found := storedAck(t, h, "alice", "c-send"); !found || got != ack {
		t.Fatalf("receipt %+v (found %v), ack %+v", got, found, ack)
	}

	// Two identical commands race (another hub): the loser read no receipt,
	// so its batch meets the winner's and fails on it. It returns the
	// winner's answer and changes nothing.
	rows, writes := len(h.outbox(th.ID)), len(h.r.writeIDs(th.ID))
	rs.missNext.Store(true)
	if again := h.do(alice, cmd); again != ack {
		t.Fatalf("race loser: %+v, winner %+v", again, ack)
	}
	if len(h.runs(th.ID)) != 1 || len(h.outbox(th.ID)) != rows || len(h.r.writeIDs(th.ID)) != writes {
		t.Fatal("the losing command did something")
	}
}

// ---- B. a decision is one batch ----

func TestConcurrentAnswersOneWins(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	var wg sync.WaitGroup
	acks := make([]agent.Ack, 2)
	start := make(chan struct{})
	for i := range acks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := respond(req, agent.DecideAllow)
			cmd.ClientID = fmt.Sprintf("c-answer-%d", i)
			ctx, cancel := context.WithTimeout(bg, 10*time.Second)
			defer cancel()
			<-start
			acks[i] = h.m.Do(ctx, alice, cmd)
		}()
	}
	close(start)
	wg.Wait()
	ok, lost := 0, 0
	for _, a := range acks {
		switch {
		case a.OK:
			ok++
		case a.Code == CodeAlreadyAnswered && a.By == "alice":
			lost++
		default:
			t.Errorf("unexpected answer: %+v", a)
		}
	}
	if ok != 1 || lost != 1 {
		t.Fatalf("acks %+v", acks)
	}
	h.waitIdle(th.ID, 1)
	h.noMisses(p)
	n := 0
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindRespond {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d answer rows", n)
	}
	// The refusal has a receipt of its own.
	for i, a := range acks {
		if got, found := storedAck(t, h, "alice", fmt.Sprintf("c-answer-%d", i)); !found || got != a {
			t.Errorf("receipt %d: %+v (found %v), ack %+v", i, got, found, a)
		}
	}
}

// rivalStore lets another writer record an answer just before the manager's
// decision batch reaches the store.
type rivalStore struct {
	store.Store
	rival func()
	once  sync.Once
}

func (s *rivalStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if len(b.ExpectPending) > 0 {
		s.once.Do(s.rival)
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

func TestAnswerLosingToAnotherWriterIsAlreadyAnswered(t *testing.T) {
	h := newHarness(t)
	rs := &rivalStore{Store: h.mem}
	h.st = rs
	h.m.Close()
	h.m = h.newManager()
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	rs.rival = func() {
		r, err := h.mem.GetRequest(bg, req.ID)
		if err != nil {
			t.Error(err)
			return
		}
		r.AnsweredBy = "other-hub"
		if _, err := h.mem.CommitBatch(bg, th.ID, store.Batch{Requests: []agent.Request{r}}); err != nil {
			t.Error(err)
		}
	}
	cmd := respond(req, agent.DecideAllow)
	cmd.ClientID = "c-late"
	ack := h.do(alice, cmd)
	if ack.OK || ack.Code != CodeAlreadyAnswered || ack.By != "other-hub" {
		t.Fatalf("answer after a rival's: %+v", ack)
	}
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindRespond {
			t.Fatalf("the losing answer left a row: %+v", r)
		}
	}
	audit, err := h.st.ListAudit(bg, store.AuditFilter{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(audit, func(e store.AuditEntry) bool { return e.Target == req.ID }) {
		t.Fatal("the losing answer was audited as given")
	}
	if got, found := storedAck(t, h, "alice", "c-late"); !found || got != ack {
		t.Fatalf("receipt %+v (found %v)", got, found)
	}
	if again := h.do(alice, cmd); again != ack {
		t.Fatalf("repeat: %+v", again)
	}
}

func TestRespondRefusals(t *testing.T) {
	cmd := agent.ClientCommand{Type: agent.CmdRequestRespond, ClientID: "c1", RequestID: "q1", Decision: agent.DecideAllow}
	answered := agent.Request{ID: "q1", AnsweredBy: "bob"}
	open := agent.Request{ID: "q1"}
	for _, tc := range []struct {
		name     string
		req      agent.Request
		err      error
		code, by string
	}{
		{"closed after an answer", answered, agent.ErrRequestClosed, CodeAlreadyAnswered, "bob"},
		{"closed, wrapped", answered, fmt.Errorf("claude: %w", agent.ErrRequestClosed), CodeAlreadyAnswered, "bob"},
		{"closed without an answer", open, agent.ErrRequestClosed, CodeConflict, ""},
		{"process retired", answered, agent.ErrProcessRetired, CodeConflict, ""},
		{"a malformed decision", open, errors.New("claude: unknown decision"), CodeInvalid, ""},
	} {
		ack := respondRefusal(cmd, tc.req, tc.err)
		if ack.OK || ack.Code != tc.code || ack.By != tc.by || ack.ClientID != "c1" || ack.Type != agent.FrameAck || ack.Error == "" {
			t.Errorf("%s: %+v", tc.name, ack)
		}
	}
}

// ---- C. outbox states come from the log, in batches ----

// stateDropStore stores batches without the state changes of turn rows while
// drop is set: the store a hub leaves behind when it recorded those states
// after the batch, and stopped in between.
type stateDropStore struct {
	store.Store
	drop atomic.Bool
}

func (s *stateDropStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if s.drop.Load() && len(b.OutboxStates) > 0 {
		rows, err := s.Store.ListOutbox(ctx, threadID)
		if err != nil {
			return nil, err
		}
		var keep []store.OutboxState
		for _, st := range b.OutboxStates {
			if i := slices.IndexFunc(rows, func(r store.OutboxEntry) bool { return r.ID == st.ID }); i < 0 || rows[i].Kind != kindTurn {
				keep = append(keep, st)
			}
		}
		b.OutboxStates = keep
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

func TestRestartDerivesOutboxStatesFromTheLog(t *testing.T) {
	// holdSecondTurn runs one turn, then holds the second turn's write before
	// the runner logs it and stops the hub: the row is pending in the store.
	holdSecondTurn := func(h *harness, th agent.Thread) store.OutboxEntry {
		t.Helper()
		h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		gate := h.r.addHook(&writeHook{match: func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" },
			beforeLog: make(chan struct{}), once: true})
		ack := h.send(th.ID, "two")
		<-gate.reached
		h.m.Close()
		row := h.outboxByID(th.ID)[msgOfItem(th.ID, ack.ItemID)]
		if row.State != store.OutboxPending {
			t.Fatalf("held row: %+v", row)
		}
		return row
	}
	restart := func(h *harness) {
		t.Helper()
		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
	}
	logged := func(h *harness, threadID, id string) (n int, seq int64) {
		for _, l := range h.r.logOf(threadID) {
			if l.ID == id {
				n, seq = n+1, l.Seq
			}
		}
		return n, seq
	}

	t.Run("written while the hub was down: sent, not re-sent", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(echoAgent())
		row := holdSecondTurn(h, th)
		h.r.deliver(th.ID, row.ID, row.Line)
		writes := h.r.writeIDs(th.ID)
		restart(h)
		h.waitIdle(th.ID, 2)
		n, seq := logged(h, th.ID, row.ID)
		got := h.outboxByID(th.ID)[row.ID]
		if got.State != store.OutboxSent || got.SentSeq != seq || n != 1 {
			t.Fatalf("row %+v, logged %d times at %d", got, n, seq)
		}
		if w := h.r.writeIDs(th.ID); !slices.Equal(w, writes) {
			t.Fatalf("writes after the restart: %v, before %v", w[len(writes):], writes)
		}
	})

	t.Run("logged, then the process ended: unknown, not re-sent", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(echoAgent())
		row := holdSecondTurn(h, th)
		h.r.logOnly(th.ID, row.ID, row.Line)
		h.r.exit(th.ID, "killed", 137)
		restart(h)
		waitFor(t, "the row unknown and the run failed", func() bool {
			rs := h.runs(th.ID)
			return h.outboxByID(th.ID)[row.ID].State == store.OutboxUnknown && rs[1].Status == agent.RunFailed
		})
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "undelivered", row.ID)); err != nil {
			t.Fatalf("no notice: %v", err)
		}
		if n, _ := logged(h, th.ID, row.ID); n != 1 {
			t.Fatalf("the line is logged %d times: an unknown line is never re-sent", n)
		}
	})

	t.Run("states the store lost are re-derived on replay", func(t *testing.T) {
		h := newHarness(t)
		ds := &stateDropStore{Store: h.mem}
		h.st = ds
		h.m.Close()
		h.m = h.newManager()
		th := h.create(echoAgent())
		// The turn is logged and written and the agent answers it, but its
		// ack is held, so only the log's written record settles the row: and
		// that state is lost.
		h.r.addHook(&writeHook{match: func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" },
			afterLog: make(chan struct{}), once: true})
		ds.drop.Store(true)
		ack := h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		h.m.Close() // the held ack is abandoned
		ds.drop.Store(false)
		msgID := msgOfItem(th.ID, ack.ItemID)
		if r := h.outboxByID(th.ID)[msgID]; r.State != store.OutboxPending {
			t.Fatalf("setup: turn row %+v", r)
		}
		runnerSeq, writes := h.thread(th.ID).RunnerSeq, h.r.writeIDs(th.ID)
		_, seq := logged(h, th.ID, msgID)
		if seq == 0 || seq > runnerSeq {
			t.Fatalf("setup: turn logged at %d, runner_seq %d", seq, runnerSeq)
		}
		restart(h) // a pending row makes the thread one to resume
		waitFor(t, "the turn row settled", func() bool { return h.outboxByID(th.ID)[msgID].State != store.OutboxPending })
		if r := h.outboxByID(th.ID)[msgID]; r.State != store.OutboxSent || r.SentSeq != seq {
			t.Fatalf("turn row %+v, logged at %d", r, seq)
		}
		if w := h.r.writeIDs(th.ID); !slices.Equal(w, writes) {
			t.Fatalf("rows were re-sent: %v", w[len(writes):])
		}
	})
}

// ---- D. a process that breaks the approval protocol is retired ----

// queueBehindAHeldWrite brings a thread to the moment the reviewer cares
// about: a request is open, a settings change (s1) is on its way to the
// runner and held there, and an answer to the request (resp) and a model
// change (model) wait in the outbox behind it.
func queueBehindAHeldWrite(t *testing.T, h *harness) (th agent.Thread, req agent.Request, gate *writeHook, s1, resp, model string) {
	t.Helper()
	th = h.create(askOnce())
	h.send(th.ID, "work")
	req = h.pendingRequest(th.ID)
	held := func(_ string, line json.RawMessage) bool {
		return hubKind(line) == "control_request/set_permission_mode"
	}
	gate = h.r.addHook(&writeHook{match: held, beforeLog: make(chan struct{}), once: true})
	mode := agent.ModeAcceptEdits
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &mode})
	<-gate.reached
	h.mustDo(alice, respond(req, agent.DecideAllow))
	name := "sonnet"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &name})
	var sets []string
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindSet {
			sets = append(sets, r.ID)
		}
	}
	if len(sets) != 2 {
		t.Fatalf("setup: settings rows %v", sets)
	}
	resp = "resp:" + req.ID
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxPending {
		t.Fatalf("setup: answer row %+v", r)
	}
	return th, req, gate, sets[0], resp, sets[1]
}

// violation is the agent reusing an open request id for a different request.
var violation = canUseTool("r1", "tu2", "rm -rf /")

func TestFatalRetiresTheProcess(t *testing.T) {
	h := newHarness(t)
	th, req, gate, s1, resp, model := queueBehindAHeldWrite(t, h)
	h.r.emit(th.ID, violation)

	waitFor(t, "the outbox settled for the retired process", func() bool {
		rows := h.outboxByID(th.ID)
		return rows[resp].State == store.OutboxUndeliverable && rows[model].State == store.OutboxUndeliverable &&
			rows[s1].State == store.OutboxUnknown
	})
	if r := h.outboxByID(th.ID)[resp].Reason; !strings.Contains(r, "reused a request id") {
		t.Errorf("reason %q does not carry the adapter's", r)
	}
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "fatal", "run1.1")); err != nil {
		t.Errorf("no notice on the thread: %v", err)
	}
	if got, _ := h.st.GetRequest(bg, req.ID); got.Status != agent.ReqCancelled {
		t.Errorf("request %s", got.Status)
	}
	waitFor(t, "the process stopped and its run failed", func() bool {
		rs := h.runs(th.ID)
		return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) && rs[0].Status == agent.RunFailed
	})
	if ack := h.do(alice, respond(req, agent.DecideDeny)); ack.OK {
		t.Errorf("an answer to the retired process was accepted: %+v", ack)
	}
	// The held write now meets a process that is gone.
	close(gate.beforeLog)

	// A new message runs in a new process.
	ack := h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	for _, id := range []string{resp, model, s1} {
		if slices.Contains(h.r.writeIDs(th.ID), id) {
			t.Errorf("%s reached the runner", id)
		}
	}
	if got := h.r.writesTo(th.ID, "run1.2"); len(got) != 2 || got[1] != msgOfItem(th.ID, ack.ItemID) {
		t.Errorf("writes to the new process: %v", got)
	}
	if rows := h.outboxByID(th.ID); rows[s1].State != store.OutboxUnknown {
		t.Errorf("the held row changed after it was settled: %+v", rows[s1])
	}
}

func TestFatalAcrossARestart(t *testing.T) {
	t.Run("violation logged while the hub was down", func(t *testing.T) {
		h := newHarness(t)
		th, _, _, s1, resp, model := queueBehindAHeldWrite(t, h)
		h.m.Close() // the held write is abandoned
		h.r.emit(th.ID, violation)
		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the outbox settled and the process stopped", func() bool {
			rows := h.outboxByID(th.ID)
			return rows[resp].State == store.OutboxUndeliverable && rows[model].State == store.OutboxUndeliverable &&
				rows[s1].State == store.OutboxUndeliverable && slices.Equal(h.r.stopsOf(), []string{"run1.1"})
		})
		ack := h.send(th.ID, "again")
		h.waitIdle(th.ID, 2)
		for _, id := range []string{resp, model, s1} {
			if slices.Contains(h.r.writeIDs(th.ID), id) {
				t.Errorf("%s reached the runner", id)
			}
		}
		if got := h.r.writesTo(th.ID, "run1.2"); len(got) != 2 || got[1] != msgOfItem(th.ID, ack.ItemID) {
			t.Errorf("writes to the new process: %v", got)
		}
	})

	t.Run("hub restarted after the cleanup, before the process stopped", func(t *testing.T) {
		h := newHarness(t)
		h.r.mu.Lock()
		h.r.holdStops = true
		h.r.mu.Unlock()
		th, _, _, s1, resp, model := queueBehindAHeldWrite(t, h)
		h.r.emit(th.ID, violation)
		waitFor(t, "the cleanup and the first stop", func() bool {
			rows := h.outboxByID(th.ID)
			return rows[resp].State == store.OutboxUndeliverable && rows[s1].State == store.OutboxUnknown && len(h.r.stopsOf()) == 1
		})
		h.m.Close()
		before := h.r.writesTo(th.ID, "run1.1")
		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
		// The new hub learns of the retirement from the log and stops the
		// process again.
		waitFor(t, "a second stop", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1", "run1.1"}) })
		// It sends the retired process nothing: a steer becomes the next run.
		sack := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Mode: agent.SendSteer, Text: "also"})
		if rs := h.runs(th.ID); len(rs) != 2 || rs[1].ID != sack.RunID || rs[1].Status != agent.RunQueued {
			t.Fatalf("the steer: %+v, runs %+v", sack, rs)
		}
		h.r.exit(th.ID, "killed", 137)
		h.waitIdle(th.ID, 2)
		if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
			t.Fatalf("written to the retired process after the restart: %v", got[len(before):])
		}
		if got := h.r.writesTo(th.ID, "run1.2"); len(got) != 2 || got[1] != msgOfItem(th.ID, h.runs(th.ID)[1].UserItemID) {
			t.Errorf("writes to the new process: %v", got)
		}
		if rows := h.outboxByID(th.ID); rows[model].State != store.OutboxUndeliverable {
			t.Errorf("model row %+v", rows[model])
		}
	})
}

// ---- F. what a subscriber sees is stored ----

func snapshotOf(t *testing.T, h *harness, threadID string) agent.SnapshotFrame {
	t.Helper()
	sub, err := h.m.Subscribe(bg, alice, threadID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	snap, ok := nextFrame(t, sub).(agent.SnapshotFrame)
	if !ok {
		t.Fatal("the first frame is not a snapshot")
	}
	return snap
}

func TestThreadStateSurvivesARestart(t *testing.T) {
	t.Run("phase, offline and the last line", func(t *testing.T) {
		h := newHarness(t)
		h.backoff = time.Hour // one failed attach, then nothing
		h.m.Close()
		h.m = h.newManager()
		th := h.create(echoAgent())
		h.r.mu.Lock()
		h.r.failAtt = 2 // one attach per hub
		h.r.mu.Unlock()
		text := strings.Repeat("é", maxLastLine+50)
		h.send(th.ID, text)
		waitFor(t, "the thread offline", func() bool { return h.thread(th.ID).Offline })
		h.m.Close()
		h.m = h.newManager()
		got := snapshotOf(t, h, th.ID).Thread
		want := strings.Repeat("é", maxLastLine)
		if got.Status != agent.ThreadStarting || got.Phase != agent.PhasePreparing || !got.Offline || got.LastLine != want {
			t.Fatalf("after a restart: status %s phase %q offline %v last line %d characters", got.Status, got.Phase, got.Offline, len([]rune(got.LastLine)))
		}
	})

	t.Run("pending kind and last line", func(t *testing.T) {
		h := newHarness(t)
		p := newPlayer(t, "07-question")
		th := h.create(p)
		h.send(th.ID, "Use the AskUserQuestion tool")
		req := h.pendingRequest(th.ID)
		waitFor(t, "the thread waiting", func() bool { return h.thread(th.ID).PendingKind == "question" })
		var newest string
		for _, it := range h.items(th.ID) {
			if text := visibleText(it); text != "" {
				newest = text
			}
		}
		h.m.Close()
		h.m = h.newManager()
		got := snapshotOf(t, h, th.ID).Thread
		if got.PendingKind != "question" || got.PendingRequestID != req.ID || got.LastLine == "" || got.LastLine != newest {
			t.Fatalf("after a restart: %+v, newest text %q", got, newest)
		}
	})
}

func TestAttachGenerationIsStoredFirstAndRises(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	var problems []string
	h.r.mu.Lock()
	h.r.onAttach = func(threadID string, gen int64) {
		th, err := h.mem.GetThread(bg, threadID)
		if err != nil || th.AttachGen != gen {
			mu.Lock()
			problems = append(problems, fmt.Sprintf("attach with generation %d, stored %d (%v)", gen, th.AttachGen, err))
			mu.Unlock()
		}
	}
	h.r.mu.Unlock()
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	attaches := func() int {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return len(h.r.attaches)
	}
	first := attaches()
	h.m.Close()
	h.m = h.newManager()
	snapshotOf(t, h, th.ID) // starts the thread's actor, which attaches
	waitFor(t, "the new hub's attach", func() bool { return attaches() > first })
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	h.r.mu.Lock()
	gens := slices.Clone(h.r.gens)
	h.r.mu.Unlock()
	for i := 1; i < len(gens); i++ {
		if gens[i] <= gens[i-1] {
			t.Fatalf("generations do not rise across the restart: %v", gens)
		}
	}
	if got := h.thread(th.ID).AttachGen; got != gens[len(gens)-1] {
		t.Fatalf("stored generation %d, last attach %d", got, gens[len(gens)-1])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(problems) > 0 {
		t.Fatal(problems)
	}
}

// ---- G. a replaced log is never applied ----

func TestReplacedLogIsNotApplied(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	before := h.thread(th.ID)
	if before.RunnerLogID != "log-"+th.ID {
		t.Fatalf("stored log id %q", before.RunnerLogID)
	}
	items := len(h.items(th.ID))
	h.r.replaceLog(th.ID,
		jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "m-foreign", "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "FOREIGN"}}}}),
		jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "foreign-session"}),
	)
	waitFor(t, "the thread failed", func() bool {
		got := h.thread(th.ID)
		return got.Status == agent.ThreadFailed && got.LastError == msgLogReplaced
	})
	got := h.thread(th.ID)
	if got.RunnerSeq != before.RunnerSeq || got.RunnerLogID != before.RunnerLogID || got.NativeSessionID != before.NativeSessionID {
		t.Fatalf("the foreign log moved the thread: %+v", got)
	}
	all := h.items(th.ID)
	if len(all) != items+1 || !strings.HasPrefix(all[len(all)-1].ID, th.ID+"/notice:log:") {
		t.Fatalf("items: %d before, %d after; newest %s", items, len(all), all[len(all)-1].ID)
	}
	for _, it := range all {
		if strings.Contains(string(it.Payload), "FOREIGN") {
			t.Fatalf("a line of the foreign log was applied: %s", it.ID)
		}
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "two"}); ack.OK || ack.Code != CodeConflict {
		t.Fatalf("send after the log was replaced: %+v", ack)
	}
}

// ---- H. a hub with no memory reads the log from the running process ----

func TestAttachFromTheRunningProcess(t *testing.T) {
	h := newHarness(t)
	rec := newRecAdapter(claude.Adapter{})
	h.adapter = rec
	h.m.Close()
	h.m = h.newManager()
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.exit(th.ID, "idle", 0)
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	h.r.mu.Lock()
	procSeq, proc := h.r.threads[th.ID].procSeq, h.r.threads[th.ID].proc
	attaches := len(h.r.attaches)
	h.r.mu.Unlock()
	if proc != "run1.2" {
		t.Fatalf("setup: running process %q", proc)
	}
	runnerSeq, events := h.thread(th.ID).RunnerSeq, len(h.events(th.ID))
	if runnerSeq < procSeq {
		t.Fatalf("setup: runner_seq %d before the process start %d", runnerSeq, procSeq)
	}
	logEnd := int64(len(h.r.logOf(th.ID)))

	h.m.Close()
	rec.reset()
	h.m = h.newManager()
	snapshotOf(t, h, th.ID)
	waitFor(t, "the session fed to the end of the log", func() bool { return slices.Contains(rec.fed(), logEnd) })
	h.r.mu.Lock()
	got := slices.Clone(h.r.attaches[attaches:])
	h.r.mu.Unlock()
	// Attached at runner_seq to read hello, then again from the start record.
	if !slices.Equal(got, []int64{runnerSeq, procSeq - 1}) {
		t.Fatalf("attaches %v, want [%d %d]", got, runnerSeq, procSeq-1)
	}
	for _, seq := range rec.fed() {
		if seq < procSeq {
			t.Fatalf("line %d of the first process was fed to the session (start of the second: %d)", seq, procSeq)
		}
	}
	if n := len(h.events(th.ID)); n != events {
		t.Fatalf("%d events after the restart, %d before: a line was committed twice", n, events)
	}
	// The rebuilt session knows the running process: the next turn goes to it.
	ack := h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if w := h.r.writesTo(th.ID, "run1.2"); w[len(w)-1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the running process: %v", w)
	}
	h.r.mu.Lock()
	starts := h.r.threads[th.ID].starts
	h.r.mu.Unlock()
	if starts != 2 {
		t.Fatalf("%d process starts, want 2", starts)
	}
}

// An idle close that races a send: the process exits just before the turn
// reaches the runner, which refuses it as for a process that is gone. The
// message never reached that process, so it runs in the next one.
func TestIdleExitRacingASendStartsANewProcess(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.addHook(&writeHook{match: func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" }, exitFirst: true, once: true})
	ack := h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	if rs := h.runs(th.ID); rs[1].Status != agent.RunCompleted {
		t.Fatalf("second run: %+v", rs[1])
	}
	if got := h.r.writesTo(th.ID, "run1.2"); len(got) != 2 || got[1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the new process: %v", got)
	}
	if r := h.outboxByID(th.ID)[msgOfItem(th.ID, ack.ItemID)]; r.State != store.OutboxSent {
		t.Fatalf("turn row %+v", r)
	}
}

// ---- I. the session id is the adapter's ----

func TestSessionIDComesFromTheAdapter(t *testing.T) {
	h := newHarness(t)
	th := h.create(nil)
	id := th.NativeSessionID
	// claude.Adapter mints a version 4 UUID; the harness's NewID never does.
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("session id %q is not the adapter's UUID", id)
	}
	if other := h.create(nil); other.NativeSessionID == id {
		t.Fatal("two threads share a session id")
	}
	if got := h.thread(th.ID); got.NativeSessionID != id {
		t.Fatalf("stored %q, returned %q", got.NativeSessionID, id)
	}
}
