package threads

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// heldStore holds the first batch that match selects just before it reaches
// the store, until the test releases it: the moment between deciding a
// command and committing it, made visible.
type heldStore struct {
	store.Store
	mu      sync.Mutex
	match   func(store.Batch) bool
	entered chan struct{}
	release chan struct{}
}

func newHeldStore(inner store.Store, match func(store.Batch) bool) *heldStore {
	return &heldStore{Store: inner, match: match, entered: make(chan struct{}), release: make(chan struct{})}
}

func (s *heldStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	s.mu.Lock()
	hold := s.match != nil && s.match(b)
	if hold {
		s.match = nil // once
	}
	s.mu.Unlock()
	if hold {
		s.entered <- struct{}{}
		<-s.release
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

// useStore rebuilds the harness's manager on st.
func (h *harness) useStore(st store.Store) {
	h.st = st
	h.m.Close()
	h.m = h.newManager()
}

// A decision held just before its commit while the policy moves (a member
// removed, a device removed, a session revoked: each bumps the version) is
// refused at the commit: no answer, no receipt, no line for the agent. A
// retry with the same clientId, by a caller built under the new version, is
// decided afresh.
func TestADecisionCannotCommitUnderARevokedPolicy(t *testing.T) {
	h := newHarness(t)
	held := newHeldStore(h.mem, func(b store.Batch) bool { return len(b.ExpectPending) > 0 })
	h.useStore(held)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	rows := len(h.outbox(th.ID))

	cmd := respond(req, agent.DecideAllow)
	cmd.ClientID = "c-held"
	got := make(chan agent.Ack, 1)
	go func() { got <- h.do(alice, cmd) }()
	<-held.entered
	if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
		t.Fatal(err)
	}
	close(held.release)
	ack := <-got

	if ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("a decision across a revocation: %+v", ack)
	}
	if _, found, err := h.st.GetReceipt(bg, "alice", "c-held"); err != nil || found {
		t.Fatalf("a refused decision left a receipt (found %v, %v)", found, err)
	}
	stored, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AnsweredBy != "" || len(stored.Answer) != 0 || len(h.outbox(th.ID)) != rows {
		t.Fatalf("a refused decision wrote something: %+v", stored)
	}

	// The same clientId from a caller built under the new version.
	fresh := alice
	fresh.Policy = 2
	h.mustDo(fresh, cmd)
	h.waitIdle(th.ID, 1)
}

// The same holds for a plain send: a run started across a revocation would
// be a command carried out for someone no longer allowed.
func TestASendCannotCommitUnderARevokedPolicy(t *testing.T) {
	h := newHarness(t)
	held := newHeldStore(h.mem, func(b store.Batch) bool { return b.Receipt != nil })
	h.useStore(held)
	th := h.create(newPlayer(t, "01-plain-tool"))

	got := make(chan agent.Ack, 1)
	go func() {
		got <- h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ClientID: "c-send", ThreadID: th.ID, Text: "ls"})
	}()
	<-held.entered
	if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
		t.Fatal(err)
	}
	close(held.release)
	if ack := <-got; ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("a send across a revocation: %+v", ack)
	}
	if len(h.runs(th.ID)) != 0 || len(h.outbox(th.ID)) != 0 {
		t.Fatal("a refused send started something")
	}
	if _, found, _ := h.st.GetReceipt(bg, "alice", "c-send"); found {
		t.Fatal("a refused send left a receipt")
	}
}

// A thread whose creator's authority moved while it was being created is
// not created.
func TestCreateThreadRefusedUnderARevokedPolicy(t *testing.T) {
	h := newHarness(t)
	held := newHeldStore(h.mem, func(store.Batch) bool { return true })
	h.useStore(held)
	got := make(chan error, 1)
	go func() {
		_, err := h.m.CreateThread(bg, alice, ThreadSpec{Machine: "m1", Cwd: "/p", Agent: agent.KindClaude})
		got <- err
	}()
	<-held.entered
	if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
		t.Fatal(err)
	}
	close(held.release)
	if err := <-got; !errors.Is(err, ErrForbidden) {
		t.Fatalf("creation across a revocation: %v", err)
	}
	ts, err := h.st.ListThreads(bg, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	if err != nil || len(ts) != 0 {
		t.Fatalf("threads after a refused creation: %v %v", ts, err)
	}
}

// Config.Visible narrows the manager itself: a thread it hides answers every
// call exactly as a missing thread does, whatever the caller checked first.
func TestAHiddenThreadAnswersAsAMissingOne(t *testing.T) {
	h := newHarness(t)
	th := h.create(newPlayer(t, "02-approve"))
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	h.m.Close()
	h.m = New(Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: h.r,
		Now: func() int64 { return testNow }, NewID: h.newID, NewTimer: h.timers.newTimer,
		// The hub's rule, in short: an admin does not see another admin's
		// threads; alice counts as one here.
		Visible: func(c agent.Caller, t agent.Thread) bool { return t.Owner == c.Login },
	})
	t.Cleanup(h.m.Close)

	title := "mine now"
	pairs := [][2]agent.ClientCommand{
		{{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "hi"}, {Type: agent.CmdMessageSend, ThreadID: "t-missing", Text: "hi"}},
		{{Type: agent.CmdRunInterrupt, ThreadID: th.ID}, {Type: agent.CmdRunInterrupt, ThreadID: "t-missing"}},
		{{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title}, {Type: agent.CmdThreadSet, ThreadID: "t-missing", Title: &title}},
		{respond(req, agent.DecideAllow), respond(agent.Request{ID: "q-missing"}, agent.DecideAllow)},
	}
	for _, pair := range pairs {
		pair[0].ClientID, pair[1].ClientID = "c-same", "c-same"
		hidden, missing := h.do(admin, pair[0]), h.do(admin, pair[1])
		if hidden.OK || hidden != missing {
			t.Errorf("%s: hidden %+v, missing %+v", pair[0].Type, hidden, missing)
		}
	}
	_, errHidden := h.m.Subscribe(bg, admin, th.ID, nil)
	_, errMissing := h.m.Subscribe(bg, admin, "t-missing", nil)
	if !errors.Is(errHidden, ErrNotFound) || !errors.Is(errMissing, ErrNotFound) || errHidden.Error() != errMissing.Error() {
		t.Errorf("subscribe: hidden %v, missing %v", errHidden, errMissing)
	}
	// The title is the one alice's first message gave it.
	if got := h.thread(th.ID); got.Title != "touch d.txt" {
		t.Fatalf("a hidden thread was changed: %+v", got)
	}
	// The owner still sees it through the same manager.
	h.mustDo(alice, respond(req, agent.DecideAllow))
}

// A decision made with a person session's authority, held after the
// manager's own MayApprove check and before its commit while the session
// ends by the clock alone (no policy version moves), is refused by the
// store's clock at the commit: forbidden, no receipt, the request still
// pending, no line for the agent. The retry, from a session confirmed again,
// is decided afresh.
func TestADecisionCannotCommitAfterItsSessionExpires(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	storeNow := int64(testNow)
	h.mem.SetNow(func() int64 { mu.Lock(); defer mu.Unlock(); return storeNow })
	held := newHeldStore(h.mem, func(b store.Batch) bool { return len(b.ExpectPending) > 0 })
	h.useStore(held)
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	rows := len(h.outbox(th.ID))

	cmd := respond(req, agent.DecideAllow)
	cmd.ClientID = "c-late"
	got := make(chan agent.Ack, 1)
	go func() { got <- h.do(alice, cmd) }()
	<-held.entered // decided with MayApprove true; not committed
	mu.Lock()
	storeNow = alice.SessionExpiresAt // MayApprove is false from this moment
	mu.Unlock()
	close(held.release)
	ack := <-got

	if ack.OK || ack.Code != CodeForbidden || ack.Error != msgExpired {
		t.Fatalf("a decision after its session ended: %+v", ack)
	}
	if _, found, err := h.st.GetReceipt(bg, "alice", "c-late"); err != nil || found {
		t.Fatalf("a refused decision left a receipt (found %v, %v)", found, err)
	}
	stored, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != agent.ReqPending || stored.AnsweredBy != "" || len(stored.Answer) != 0 || len(h.outbox(th.ID)) != rows {
		t.Fatalf("a refused decision wrote something: %+v", stored)
	}

	// Confirmed again: a later session, and the store's clock before it.
	fresh := alice
	fresh.SessionExpiresAt = alice.SessionExpiresAt + 3_600_000
	h.mustDo(fresh, cmd)
	h.waitIdle(th.ID, 1)
}

// The commit fence (Config.CommitGate; reviews/chat-core-b7-974546e.md
// finding 1). A gate that refuses stops a decided command from writing
// anything: forbidden, no receipt, the request still pending, no line for
// the agent. A gate that admits is held until the store's commit returned.
// Batches that carry no caller's authority (the agent's own progress) never
// ask it.
func TestTheCommitGateFencesEveryCommandCommit(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	refuse := false
	inCommit, released := false, false
	var heldAcrossCommit []bool
	asked := 0
	h.commitGate = func(context.Context) (func(), bool) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		if refuse {
			return nil, false
		}
		inCommit = true
		return func() {
			mu.Lock()
			defer mu.Unlock()
			inCommit, released = false, true
		}, true
	}
	h.useStore(&observedStore{Store: h.mem, saw: func(b store.Batch) {
		if b.Receipt == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		heldAcrossCommit = append(heldAcrossCommit, inCommit)
	}})
	p := newPlayer(t, "02-approve")
	th := h.create(p)
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	rows := len(h.outbox(th.ID))
	mu.Lock()
	for i, held := range heldAcrossCommit {
		if !held {
			t.Fatalf("command commit %d ran without the gate held", i)
		}
	}
	if !released {
		t.Fatal("the gate was never released")
	}
	if asked != 2 {
		t.Fatalf("the gate was asked %d times, want 2 (the creation and the send; never for the agent's progress)", asked)
	}
	refuse = true
	mu.Unlock()

	cmd := respond(req, agent.DecideAllow)
	cmd.ClientID = "c-paused"
	ack := h.do(alice, cmd)
	if ack.OK || ack.Code != CodeForbidden || ack.Error != msgPaused {
		t.Fatalf("a refused commit: %+v", ack)
	}
	if _, found, err := h.st.GetReceipt(bg, "alice", "c-paused"); err != nil || found {
		t.Fatalf("a refused commit left a receipt (found %v, %v)", found, err)
	}
	stored, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != agent.ReqPending || stored.AnsweredBy != "" || len(stored.Answer) != 0 || len(h.outbox(th.ID)) != rows {
		t.Fatalf("a refused commit wrote something: %+v", stored)
	}

	// The gate admits again: the same command is decided afresh and commits.
	mu.Lock()
	refuse = false
	mu.Unlock()
	h.mustDo(alice, cmd)
	h.waitIdle(th.ID, 1)
}

// observedStore calls saw with every batch before committing it.
type observedStore struct {
	store.Store
	saw func(store.Batch)
}

func (s *observedStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	s.saw(b)
	return s.Store.CommitBatch(ctx, threadID, b)
}
