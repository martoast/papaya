package memstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The tests in this file hold memstore to the block "Rules every
// implementation enforces inside CommitBatch" of internal/store.

// askedRequest is a stored request as the thread manager writes one.
func askedRequest() agent.Request {
	return agent.Request{
		ID: "q1", RunID: "r1", ItemID: "i1", Kind: agent.ReqCommand, Status: agent.ReqPending,
		NativeID: "n1", Proc: "run1.1", Payload: json.RawMessage(`{"command":"ls"}`), CreatedAt: 10,
	}
}

func storeWith(t *testing.T, reqs ...agent.Request) *Store {
	t.Helper()
	s := newStore(t, "t1")
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: reqs}); err != nil {
		t.Fatal(err)
	}
	return s
}

func mustRequest(t *testing.T, s *Store, id string) agent.Request {
	t.Helper()
	r, err := s.GetRequest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// requestSame compares two requests field by field.
func requestSame(a, b agent.Request) bool {
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b) && string(a.Payload) == string(b.Payload) && string(a.Answer) == string(b.Answer)
}

// decision is the manager's decision batch: the answered request, guarded by
// ExpectPending and ExpectProc, with its audit row and its answer line.
func decision(r agent.Request, by, rowID string) store.Batch {
	r.Answer, r.AnsweredBy = json.RawMessage(`{"decision":"allow","by":"`+by+`"}`), by
	return store.Batch{
		Requests: []agent.Request{r}, ExpectPending: []string{r.ID}, ExpectProc: r.Proc,
		Audit:  []store.AuditEntry{{Action: "request.allow", Actor: by, Target: r.ID}},
		Outbox: []store.OutboxEntry{{ID: rowID, Kind: "respond", RequestID: r.ID}},
	}
}

func TestExpectPendingMeansUndecided(t *testing.T) {
	answerOnly, byOnly := askedRequest(), askedRequest()
	answerOnly.ID, answerOnly.Answer = "q-answer", json.RawMessage(`{"decision":"deny"}`)
	byOnly.ID, byOnly.AnsweredBy = "q-by", "bob"
	s := storeWith(t, askedRequest(), answerOnly, byOnly)
	for _, id := range []string{"q-answer", "q-by"} {
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{ExpectPending: []string{id}, Audit: []store.AuditEntry{{Action: "x"}}}); !errors.Is(err, store.ErrConflict) {
			t.Errorf("%s: err = %v, want a conflict", id, err)
		}
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{ExpectPending: []string{"q1"}, Audit: []store.AuditEntry{{Action: "x"}}}); err != nil {
		t.Fatalf("an undecided request: %v", err)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 1 {
		t.Fatalf("audit = %+v, want the one batch that passed", a)
	}
}

func TestExpectProc(t *testing.T) {
	noProc := askedRequest()
	noProc.ID, noProc.Proc = "q-noproc", ""
	cases := []struct {
		name, id, proc string
		ok             bool
	}{
		{"the asking process", "q1", "run1.1", true},
		{"another process", "q1", "run1.2", false},
		{"a request whose process is unknown", "q-noproc", "run1.1", false},
		{"no process expected", "q-noproc", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := storeWith(t, askedRequest(), noProc)
			b := decision(mustRequest(t, s, tc.id), "alice", "o1")
			b.ExpectProc = tc.proc
			_, err := s.CommitBatch(ctx, "t1", b)
			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, store.ErrConflict)) {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if got := mustRequest(t, s, tc.id); !tc.ok && (got.AnsweredBy != "" || len(outbox(t, s, "t1")) != 0) {
				t.Fatalf("a refused decision was applied: %+v", got)
			}
		})
	}
}

func TestExpectPolicy(t *testing.T) {
	s := newStore(t, "t1")
	v, _ := s.PolicyVersion(ctx)
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{ExpectPolicy: v, Audit: []store.AuditEntry{{Action: "a"}}}); err != nil {
		t.Fatalf("current version: %v", err)
	}
	if _, err := s.BumpPolicyVersion(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{ExpectPolicy: v, Audit: []store.AuditEntry{{Action: "b"}}}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("revoked version: %v", err)
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Audit: []store.AuditEntry{{Action: "c"}}}); err != nil {
		t.Fatalf("no version expected: %v", err)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 2 || a[0].Action != "a" || a[1].Action != "c" {
		t.Fatalf("audit = %+v", a)
	}
}

func TestRequestIsImmutable(t *testing.T) {
	cases := map[string]func(*agent.Request){
		"kind":       func(r *agent.Request) { r.Kind = agent.ReqFileChange },
		"native id":  func(r *agent.Request) { r.NativeID = "n2" },
		"proc":       func(r *agent.Request) { r.Proc = "run1.2" },
		"proc empty": func(r *agent.Request) { r.Proc = "" },
		"run":        func(r *agent.Request) { r.RunID = "" },
		"item":       func(r *agent.Request) { r.ItemID = "i2" },
		"payload":    func(r *agent.Request) { r.Payload = json.RawMessage(`{"command":"rm -rf /"}`) },
		"created at": func(r *agent.Request) { r.CreatedAt = 11 },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			s := storeWith(t, askedRequest())
			r := askedRequest()
			r.Status, r.ResolvedAt = agent.ReqResolved, 20
			spoil(&r)
			_, err := s.CommitBatch(ctx, "t1", store.Batch{
				Requests: []agent.Request{r}, Items: []agent.Item{{ID: "i9"}}, Events: []agent.Event{{Kind: agent.EventRequest}},
			})
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("err = %v, want a conflict", err)
			}
			if got := mustRequest(t, s, "q1"); !requestSame(got, func() agent.Request { a := askedRequest(); a.ThreadID = "t1"; return a }()) {
				t.Fatalf("request changed: %+v", got)
			}
			if _, err := s.GetItem(ctx, "i9"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("the rest of the batch was applied")
			}
		})
	}
	t.Run("another thread", func(t *testing.T) {
		s := storeWith(t, askedRequest())
		mustCreate(t, s, agent.Thread{ID: "t2", Owner: "alice"})
		r := askedRequest()
		r.ThreadID = "t2"
		if _, err := s.CommitBatch(ctx, "t2", store.Batch{Requests: []agent.Request{r}}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRequestAttributionIsKept(t *testing.T) {
	s := storeWith(t, askedRequest())
	if _, err := s.CommitBatch(ctx, "t1", decision(askedRequest(), "alice", "o1")); err != nil {
		t.Fatal(err)
	}
	decided := mustRequest(t, s, "q1")
	// The adapter's later update: resolved, another answer shape, no answerer.
	r := askedRequest()
	r.Status, r.ResolvedAt, r.Answer = agent.ReqResolved, 30, json.RawMessage(`{"decision":"allow"}`)
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{r}}); err != nil {
		t.Fatal(err)
	}
	got := mustRequest(t, s, "q1")
	if got.Status != agent.ReqResolved || got.ResolvedAt != 30 || got.AnsweredBy != "alice" || string(got.Answer) != string(decided.Answer) {
		t.Fatalf("after the adapter's update: %+v (answer %s)", got, got.Answer)
	}
	// An upsert that would clear or replace the attribution keeps it.
	r.Answer, r.AnsweredBy = nil, ""
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{r}}); err != nil {
		t.Fatal(err)
	}
	r.Answer, r.AnsweredBy = json.RawMessage(`{"decision":"deny"}`), "mallory"
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{r}}); err != nil {
		t.Fatal(err)
	}
	if again := mustRequest(t, s, "q1"); !requestSame(again, got) {
		t.Fatalf("attribution changed:\n got %+v\nwant %+v", again, got)
	}
}

func TestRequestStatusMovesOnlyForward(t *testing.T) {
	finals := []string{agent.ReqResolved, agent.ReqCancelled, agent.ReqExpired, agent.ReqUndeliverable}
	for _, first := range finals {
		for _, then := range append([]string{agent.ReqPending}, finals...) {
			t.Run(first+" then "+then, func(t *testing.T) {
				s := storeWith(t, askedRequest())
				r := askedRequest()
				r.Status, r.ResolvedAt = first, 20
				if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{r}}); err != nil {
					t.Fatalf("pending -> %s: %v", first, err)
				}
				r.Status, r.ResolvedAt = then, 40
				if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{r}}); err != nil {
					t.Fatal(err)
				}
				if got := mustRequest(t, s, "q1"); got.Status != first || got.ResolvedAt != 20 {
					t.Fatalf("status %s at %d, want %s at 20", got.Status, got.ResolvedAt, first)
				}
				if then == agent.ReqPending {
					if p, _ := s.ListPendingRequests(ctx, "t1"); len(p) != 0 {
						t.Fatalf("reopened: %+v", p)
					}
				}
			})
		}
	}
}

// TestDecisionCannotBeRepeatedAfterAStaleUpsert is the order a late
// projection can produce: a decision, then a replayed "pending" update of the
// same request, then a second decision.
func TestDecisionCannotBeRepeatedAfterAStaleUpsert(t *testing.T) {
	s := storeWith(t, askedRequest())
	if _, err := s.CommitBatch(ctx, "t1", decision(askedRequest(), "alice", "resp-1")); err != nil {
		t.Fatal(err)
	}
	stale := askedRequest() // pending, unanswered
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{stale}}); err != nil {
		t.Fatal(err)
	}
	_, err := s.CommitBatch(ctx, "t1", decision(askedRequest(), "bob", "resp-2"))
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second decision: %v", err)
	}
	got := mustRequest(t, s, "q1")
	if got.AnsweredBy != "alice" || string(got.Answer) != `{"decision":"allow","by":"alice"}` || got.Status != agent.ReqPending {
		t.Fatalf("request %+v (answer %s)", got, got.Answer)
	}
	rows := 0
	for _, r := range outbox(t, s, "t1") {
		if r.Kind == "respond" {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("%d answer rows", rows)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 1 || a[0].Actor != "alice" {
		t.Fatalf("audit = %+v", a)
	}
}

func TestOutboxRowsStartPending(t *testing.T) {
	s := newStore(t, "t1")
	for _, st := range []string{store.OutboxSent, store.OutboxUndeliverable, store.OutboxUnknown, "bogus"} {
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o-" + st, State: st, SentSeq: 3}}}); !errors.Is(err, store.ErrConflict) {
			t.Errorf("inserted as %s: %v", st, err)
		}
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}, {ID: "o2", State: store.OutboxPending}}}); err != nil {
		t.Fatal(err)
	}
	if ob := outbox(t, s, "t1"); len(ob) != 2 || ob[0].State != store.OutboxPending || ob[1].State != store.OutboxPending {
		t.Fatalf("outbox = %+v", ob)
	}
}

func TestOutboxTransitions(t *testing.T) {
	states := []string{store.OutboxPending, store.OutboxSent, store.OutboxUndeliverable, store.OutboxUnknown}
	allowed := map[[2]string]bool{
		{store.OutboxPending, store.OutboxSent}:          true,
		{store.OutboxPending, store.OutboxUndeliverable}: true,
		{store.OutboxPending, store.OutboxUnknown}:       true,
		{store.OutboxUnknown, store.OutboxSent}:          true,
		{store.OutboxUndeliverable, store.OutboxSent}:    true,
	}
	for _, from := range states {
		for _, to := range append(states, "bogus") {
			t.Run(from+" to "+to, func(t *testing.T) {
				s := newStore(t, "t1")
				if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}}}); err != nil {
					t.Fatal(err)
				}
				if from != store.OutboxPending {
					if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{{ID: "o1", State: from, SentSeq: 5, Reason: "first"}}}); err != nil {
						t.Fatal(err)
					}
				}
				before := outbox(t, s, "t1")[0]
				_, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{{ID: "o1", State: to, SentSeq: 9, Reason: "second"}}})
				after := outbox(t, s, "t1")[0]
				if !allowed[[2]string{from, to}] {
					if !errors.Is(err, store.ErrConflict) || fmt.Sprintf("%+v", after) != fmt.Sprintf("%+v", before) {
						t.Fatalf("err = %v, row %+v -> %+v", err, before, after)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				want := store.OutboxEntry{ID: "o1", ThreadID: "t1", State: to, Reason: "second"}
				if to == store.OutboxSent {
					want.SentSeq, want.Reason = 9, ""
				}
				if fmt.Sprintf("%+v", after) != fmt.Sprintf("%+v", want) {
					t.Fatalf("row %+v, want %+v", after, want)
				}
			})
		}
	}
	t.Run("sent needs a runner sequence", func(t *testing.T) {
		s := newStore(t, "t1")
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}}}); err != nil {
			t.Fatal(err)
		}
		for _, b := range []store.Batch{
			{OutboxStates: []store.OutboxState{{ID: "o1", State: store.OutboxSent}}},
			// also for a row added by the same batch
			{Outbox: []store.OutboxEntry{{ID: "o2"}}, OutboxStates: []store.OutboxState{{ID: "o2", State: store.OutboxSent}}},
		} {
			if _, err := s.CommitBatch(ctx, "t1", b); !errors.Is(err, store.ErrConflict) {
				t.Fatalf("sent without SentSeq: %v", err)
			}
		}
		if ob := outbox(t, s, "t1"); len(ob) != 1 || ob[0].State != store.OutboxPending {
			t.Fatalf("outbox = %+v", ob)
		}
	})
	t.Run("two changes of one row in a batch are checked in order", func(t *testing.T) {
		s := newStore(t, "t1")
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}, {ID: "o2"}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
			{ID: "o1", State: store.OutboxUnknown, Reason: "r"}, {ID: "o1", State: store.OutboxSent, SentSeq: 7},
		}}); err != nil {
			t.Fatalf("pending -> unknown -> sent: %v", err)
		}
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
			{ID: "o2", State: store.OutboxSent, SentSeq: 8}, {ID: "o2", State: store.OutboxUnknown},
		}}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("pending -> sent -> unknown: %v", err)
		}
		ob := outbox(t, s, "t1")
		if ob[0].State != store.OutboxSent || ob[0].SentSeq != 7 || ob[1].State != store.OutboxPending {
			t.Fatalf("outbox = %+v", ob)
		}
	})
}

// A refused outbox change fails the whole batch: the receipt and the request
// change committed with it are not applied either.
func TestOutboxRefusalRollsBackTheBatch(t *testing.T) {
	for name, bad := range map[string]store.OutboxState{
		"a final row changed": {ID: "o-sent", State: store.OutboxUnknown},
		"an unknown id":       {ID: "o-nope", State: store.OutboxUnknown},
		"sent without a seq":  {ID: "o-pending", State: store.OutboxSent},
	} {
		t.Run(name, func(t *testing.T) {
			s := storeWith(t, askedRequest())
			if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o-sent"}, {ID: "o-pending"}}}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{{ID: "o-sent", State: store.OutboxSent, SentSeq: 2}}}); err != nil {
				t.Fatal(err)
			}
			r := askedRequest()
			r.Status, r.ResolvedAt = agent.ReqCancelled, 50
			_, err := s.CommitBatch(ctx, "t1", store.Batch{
				Requests: []agent.Request{r},
				Receipt:  &store.Receipt{Principal: "alice", ClientID: "c1", PayloadHash: "h"},
				OutboxStates: []store.OutboxState{
					{ID: "o-pending", State: store.OutboxUndeliverable, Reason: "gone"}, bad,
				},
			})
			if err == nil {
				t.Fatal("the batch was applied")
			}
			if _, found, _ := s.GetReceipt(ctx, "alice", "c1"); found {
				t.Error("the receipt was stored")
			}
			if got := mustRequest(t, s, "q1"); got.Status != agent.ReqPending {
				t.Errorf("the request changed: %s", got.Status)
			}
			if ob := outbox(t, s, "t1"); ob[1].State != store.OutboxPending || ob[1].Reason != "" {
				t.Errorf("the valid change was applied: %+v", ob[1])
			}
		})
	}
}
