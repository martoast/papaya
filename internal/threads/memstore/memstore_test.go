package memstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

var ctx = context.Background()

func ptr[T any](v T) *T { return &v }

func mustCreate(t *testing.T, s *Store, th agent.Thread) {
	t.Helper()
	if err := s.CreateThread(ctx, th); err != nil {
		t.Fatalf("CreateThread(%s): %v", th.ID, err)
	}
}

func newStore(t *testing.T, ids ...string) *Store {
	t.Helper()
	s := New()
	for _, id := range ids {
		mustCreate(t, s, agent.Thread{ID: id, Owner: "alice", Machine: "m1", Status: agent.ThreadIdle})
	}
	return s
}

func mustThread(t *testing.T, s *Store, id string) agent.Thread {
	t.Helper()
	th, err := s.GetThread(ctx, id)
	if err != nil {
		t.Fatalf("GetThread(%s): %v", id, err)
	}
	return th
}

// updateThread applies a thread patch the only way the store allows: as a
// batch. It returns the stored thread.
func updateThread(s *Store, id string, p store.ThreadPatch) (agent.Thread, error) {
	if _, err := s.CommitBatch(ctx, id, store.Batch{ThreadPatch: &p}); err != nil {
		return agent.Thread{}, err
	}
	return s.GetThread(ctx, id)
}

// outbox lists every row of a thread through the interface.
func outbox(t *testing.T, s *Store, threadID string) []store.OutboxEntry {
	t.Helper()
	rows, err := s.ListOutbox(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func queuedRun(threadID string, ordinal, pos int) (agent.Run, agent.Item) {
	id := fmt.Sprintf("r%d", ordinal)
	r := agent.Run{ID: id, ThreadID: threadID, Ordinal: ordinal, Status: agent.RunQueued, QueuePos: pos, Origin: agent.OriginHuman}
	it := agent.Item{ID: "u" + id, Type: agent.ItemUserMessage, Status: agent.ItemPending,
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"msg %d","intent":"queued"}`, ordinal))}
	return r, it
}

func TestConcurrentUse(t *testing.T) {
	s := newStore(t, "t1", "t2")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			th := []string{"t1", "t2"}[i%2]
			if _, err := s.AppendEvent(ctx, agent.Event{ThreadID: th, Kind: agent.EventThread}); err != nil {
				t.Error(err)
			}
			if _, _, err := s.ListEventsAfter(ctx, "", 0, 0, 0); err != nil {
				t.Error(err)
			}
			if _, err := s.ListThreads(ctx, store.ThreadFilter{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	evs, _, _ := s.ListEventsAfter(ctx, "", 0, 0, 0)
	if len(evs) != 20 {
		t.Fatalf("got %d events, want 20", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, ev.Seq)
		}
	}
}

func TestCommitBatchAppliesEverything(t *testing.T) {
	s := newStore(t, "t1")
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{
		Requests: []agent.Request{{ID: "q0", Status: agent.ReqPending}},
		Outbox:   []store.OutboxEntry{{ID: "o0", Kind: "respond"}},
	}); err != nil {
		t.Fatal(err)
	}
	b := store.Batch{
		Items:       []agent.Item{{ID: "i1", Pos: 1, Type: agent.ItemAssistantMessage, Payload: json.RawMessage(`{"text":"hi"}`)}},
		Requests:    []agent.Request{{ID: "q1", Kind: agent.ReqCommand, Status: agent.ReqPending}},
		Runs:        []agent.Run{{ID: "r1", Ordinal: 1, Status: agent.RunRunning}},
		ThreadPatch: &store.ThreadPatch{Status: ptr(string(agent.ThreadRunning)), ActiveRunID: ptr("r1"), UpdatedAt: 50},
		Events: []agent.Event{
			{Kind: agent.EventItem, Payload: json.RawMessage(`{}`)},
			{ThreadID: "t1", Kind: agent.EventRun, Payload: json.RawMessage(`{}`)},
		},
		AdvanceRunnerSeq: ptr(int64(7)),
		Outbox:           []store.OutboxEntry{{ID: "o1", Kind: "turn"}, {ID: "o2", Kind: "set", State: store.OutboxPending}},
		Audit:            []store.AuditEntry{{Action: "message.send", ThreadID: "t1"}},
		ExpectPending:    []string{"q0"},
		Receipt:          &store.Receipt{Principal: "alice", ClientID: "c1", PayloadHash: "h", ResultJSON: []byte(`{"ok":true}`), CreatedAt: 3},
		// one stored row and two added by this same batch
		OutboxStates: []store.OutboxState{
			{ID: "o0", State: store.OutboxUndeliverable, Reason: "gone"},
			{ID: "o1", State: store.OutboxSent, SentSeq: 11},
			{ID: "o2", State: store.OutboxSent, SentSeq: 12},
		},
	}
	evs, err := s.CommitBatch(ctx, "t1", b)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Seq != 1 || evs[1].Seq != 2 || evs[0].ThreadID != "t1" {
		t.Fatalf("events = %+v", evs)
	}
	th := mustThread(t, s, "t1")
	if th.LastSeq != 2 || th.RunnerSeq != 7 || th.Status != agent.ThreadRunning || th.ActiveRunID != "r1" || th.UpdatedAt != 50 {
		t.Fatalf("thread = %+v", th)
	}
	if it, err := s.GetItem(ctx, "i1"); err != nil || it.ThreadID != "t1" {
		t.Fatalf("item = %+v, %v", it, err)
	}
	if q, err := s.GetRequest(ctx, "q1"); err != nil || q.ThreadID != "t1" {
		t.Fatalf("request = %+v, %v", q, err)
	}
	if r, err := s.GetRun(ctx, "r1"); err != nil || r.ThreadID != "t1" {
		t.Fatalf("run = %+v, %v", r, err)
	}
	ob := outbox(t, s, "t1")
	if len(ob) != 3 || ob[0].State != store.OutboxUndeliverable || ob[1].State != store.OutboxSent || ob[1].SentSeq != 11 || ob[2].State != store.OutboxSent || ob[2].SentSeq != 12 {
		t.Fatalf("outbox = %+v", ob)
	}
	if ob[0].Reason != "gone" || ob[1].Reason != "" {
		t.Fatalf("reasons = %q, %q", ob[0].Reason, ob[1].Reason)
	}
	if rc, found, err := s.GetReceipt(ctx, "alice", "c1"); err != nil || !found || string(rc.ResultJSON) != `{"ok":true}` || rc.PayloadHash != "h" {
		t.Fatalf("receipt = %+v %v %v", rc, found, err)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 1 {
		t.Fatalf("audit = %+v", a)
	}

	// Upsert by id replaces rows; the runner seq never goes backwards.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		Items:            []agent.Item{{ID: "i1", Pos: 1, Status: agent.ItemCompleted}},
		AdvanceRunnerSeq: ptr(int64(3)),
		Events:           []agent.Event{{Kind: agent.EventItem}},
	})
	if err != nil {
		t.Fatal(err)
	}
	th = mustThread(t, s, "t1")
	if th.RunnerSeq != 7 || th.LastSeq != 3 {
		t.Fatalf("runnerSeq=%d lastSeq=%d, want 7 and 3", th.RunnerSeq, th.LastSeq)
	}
	if it, _ := s.GetItem(ctx, "i1"); it.Status != agent.ItemCompleted {
		t.Fatalf("item not upserted: %+v", it)
	}
}

func TestCommitBatchAtomicOnError(t *testing.T) {
	setup := func(t *testing.T) *Store {
		s := newStore(t, "t1", "t2")
		mustCreate(t, s, agent.Thread{ID: "named", Owner: "alice", Name: "Atlas"})
		if _, err := s.CommitBatch(ctx, "t2", store.Batch{
			Items:    []agent.Item{{ID: "foreign-item"}},
			Runs:     []agent.Run{{ID: "foreign-run", Ordinal: 1}},
			Outbox:   []store.OutboxEntry{{ID: "o-used"}},
			Requests: []agent.Request{{ID: "q-foreign", Status: agent.ReqPending}},
		}); err != nil {
			t.Fatal(err)
		}
		// t1 holds a pending request, one answered but not yet delivered (still
		// pending), one resolved, a pending outbox row, and a used receipt.
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{
			Requests: []agent.Request{
				{ID: "q-pending", Status: agent.ReqPending},
				{ID: "q-answered", Status: agent.ReqPending, AnsweredBy: "bob"},
				{ID: "q-done", Status: agent.ReqResolved},
			},
			Outbox:  []store.OutboxEntry{{ID: "o-t1"}},
			Receipt: &store.Receipt{Principal: "alice", ClientID: "c-used", PayloadHash: "h"},
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	// good is a batch that would succeed; each case spoils one part of it.
	good := func() store.Batch {
		return store.Batch{
			Items:            []agent.Item{{ID: "i1"}},
			Requests:         []agent.Request{{ID: "q1", Status: agent.ReqPending}},
			Runs:             []agent.Run{{ID: "r1", Ordinal: 1}},
			ThreadPatch:      &store.ThreadPatch{Title: ptr("new")},
			Events:           []agent.Event{{Kind: agent.EventItem}},
			AdvanceRunnerSeq: ptr(int64(9)),
			Outbox:           []store.OutboxEntry{{ID: "o1"}},
			Audit:            []store.AuditEntry{{Action: "x"}},
			ExpectPending:    []string{"q-pending"},
			Receipt:          &store.Receipt{Principal: "alice", ClientID: "c-new", PayloadHash: "h"},
			OutboxStates:     []store.OutboxState{{ID: "o-t1", State: store.OutboxSent, SentSeq: 4}},
		}
	}
	cases := []struct {
		name   string
		thread string
		spoil  func(*store.Batch)
		want   error
	}{
		{"unknown thread", "nope", func(*store.Batch) {}, store.ErrNotFound},
		{"run of another thread", "t1", func(b *store.Batch) { b.Runs = append(b.Runs, agent.Run{ID: "r2", ThreadID: "t2", Ordinal: 2}) }, store.ErrConflict},
		{"item of another thread", "t1", func(b *store.Batch) { b.Items = append(b.Items, agent.Item{ID: "i2", ThreadID: "t2"}) }, store.ErrConflict},
		{"request of another thread", "t1", func(b *store.Batch) { b.Requests[0].ThreadID = "t2" }, store.ErrConflict},
		{"event of another thread", "t1", func(b *store.Batch) { b.Events = append(b.Events, agent.Event{ThreadID: "t2"}) }, store.ErrConflict},
		{"outbox of another thread", "t1", func(b *store.Batch) { b.Outbox[0].ThreadID = "t2" }, store.ErrConflict},
		{"item id owned by another thread", "t1", func(b *store.Batch) { b.Items = append(b.Items, agent.Item{ID: "foreign-item"}) }, store.ErrConflict},
		{"run id owned by another thread", "t1", func(b *store.Batch) { b.Runs = append(b.Runs, agent.Run{ID: "foreign-run", Ordinal: 5}) }, store.ErrConflict},
		{"duplicate ordinal in batch", "t1", func(b *store.Batch) { b.Runs = append(b.Runs, agent.Run{ID: "r2", Ordinal: 1}) }, store.ErrConflict},
		{"outbox id reused", "t1", func(b *store.Batch) { b.Outbox = append(b.Outbox, store.OutboxEntry{ID: "o-used"}) }, store.ErrConflict},
		{"outbox id twice in batch", "t1", func(b *store.Batch) { b.Outbox = append(b.Outbox, store.OutboxEntry{ID: "o1"}) }, store.ErrConflict},
		{"patch takes a used name", "t1", func(b *store.Batch) { b.ThreadPatch.Name = ptr("atlas") }, store.ErrConflict},
		// one pending and one already answered: neither the check nor the rest applies
		{"expect pending: answered", "t1", func(b *store.Batch) { b.ExpectPending = append(b.ExpectPending, "q-answered") }, store.ErrConflict},
		{"expect pending: resolved", "t1", func(b *store.Batch) { b.ExpectPending = append(b.ExpectPending, "q-done") }, store.ErrConflict},
		{"expect pending: missing", "t1", func(b *store.Batch) { b.ExpectPending = append(b.ExpectPending, "q-nope") }, store.ErrConflict},
		{"expect pending: other thread", "t1", func(b *store.Batch) { b.ExpectPending = append(b.ExpectPending, "q-foreign") }, store.ErrConflict},
		{"receipt exists", "t1", func(b *store.Batch) { b.Receipt.ClientID = "c-used" }, store.ErrConflict},
		{"outbox state for an unknown row", "t1", func(b *store.Batch) {
			b.OutboxStates = append(b.OutboxStates, store.OutboxState{ID: "o-nope", State: store.OutboxUnknown})
		}, store.ErrNotFound},
		{"outbox state for another thread's row", "t1", func(b *store.Batch) {
			b.OutboxStates = append(b.OutboxStates, store.OutboxState{ID: "o-used", State: store.OutboxUnknown})
		}, store.ErrConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			before := mustThread(t, s, "t1")
			b := good()
			tc.spoil(&b)
			if _, err := s.CommitBatch(ctx, tc.thread, b); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if after := mustThread(t, s, "t1"); after != before {
				t.Fatalf("thread changed: %+v -> %+v", before, after)
			}
			for _, get := range []func() error{
				func() error { _, err := s.GetItem(ctx, "i1"); return err },
				func() error { _, err := s.GetRequest(ctx, "q1"); return err },
				func() error { _, err := s.GetRun(ctx, "r1"); return err },
			} {
				if err := get(); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("row was written: %v", err)
				}
			}
			if ob := outbox(t, s, "t1"); len(ob) != 1 || ob[0].ID != "o-t1" || ob[0].State != store.OutboxPending {
				t.Fatalf("outbox written: %+v", ob)
			}
			if ob := outbox(t, s, "t2"); len(ob) != 1 || ob[0].State != store.OutboxPending {
				t.Fatalf("other thread's outbox changed: %+v", ob)
			}
			if _, found, _ := s.GetReceipt(ctx, "alice", "c-new"); found {
				t.Fatal("receipt written")
			}
			if rc, _, _ := s.GetReceipt(ctx, "alice", "c-used"); rc.PayloadHash != "h" {
				t.Fatalf("stored receipt changed: %+v", rc)
			}
			if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 0 {
				t.Fatalf("audit written: %+v", a)
			}
			if evs, _, _ := s.ListEventsAfter(ctx, "", 0, 0, 0); len(evs) != 0 {
				t.Fatalf("events written: %+v", evs)
			}
			// No seq was consumed either.
			if ev, _ := s.AppendEvent(ctx, agent.Event{ThreadID: "t1"}); ev.Seq != 1 {
				t.Fatalf("next seq = %d, want 1", ev.Seq)
			}
		})
	}
}

func TestThreadPatch(t *testing.T) {
	s := New()
	mustCreate(t, s, agent.Thread{ID: "t1", Owner: "alice", Title: "keep", ActiveRunID: "r1", PendingRequestID: "q1",
		LastError: "boom", LastErrorClass: agent.FailAPI, ContextTokens: 10, UpdatedAt: 5})

	th, err := updateThread(s, "t1", store.ThreadPatch{ActiveRunID: ptr(""), PendingRequestID: ptr(""), LastError: ptr(""),
		LastErrorClass: ptr(""), ContextTokens: ptr(0), NativeOpened: ptr(true), SettledAt: ptr(int64(9)), QueuedCount: ptr(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := agent.Thread{ID: "t1", Owner: "alice", Title: "keep", NativeOpened: true, SettledAt: 9, QueuedCount: 3, UpdatedAt: 5}
	if th != want {
		t.Fatalf("got %+v\nwant %+v", th, want)
	}
	if th, _ = updateThread(s, "t1", store.ThreadPatch{UpdatedAt: 8}); th.UpdatedAt != 8 || th.QueuedCount != 3 {
		t.Fatalf("UpdatedAt = %d, QueuedCount = %d; want 8 and 3 (nil leaves it alone)", th.UpdatedAt, th.QueuedCount)
	}
	if th, _ = updateThread(s, "t1", store.ThreadPatch{QueuedCount: ptr(0)}); th.QueuedCount != 0 {
		t.Fatalf("QueuedCount = %d, want 0", th.QueuedCount)
	}
	if got := mustThread(t, s, "t1"); got != th {
		t.Fatalf("stored %+v, returned %+v", got, th)
	}
	th, err = updateThread(s, "t1", store.ThreadPatch{Phase: ptr(agent.PhaseTools), Offline: ptr(true), PendingKind: ptr("question"),
		LastLine: ptr("last words"), AttachGen: ptr(int64(7)), RunnerLogID: ptr("log-a")})
	if err != nil {
		t.Fatal(err)
	}
	if th.Phase != agent.PhaseTools || !th.Offline || th.PendingKind != "question" || th.LastLine != "last words" || th.AttachGen != 7 || th.RunnerLogID != "log-a" {
		t.Fatalf("new fields: %+v", th)
	}
	if th, _ = updateThread(s, "t1", store.ThreadPatch{Phase: ptr(""), Offline: ptr(false)}); th.Phase != "" || th.Offline || th.LastLine != "last words" {
		t.Fatalf("clearing phase and offline: %+v", th)
	}
	// The attach generation is only ever raised.
	for _, g := range []int64{3, 7, 0} {
		if th, _ = updateThread(s, "t1", store.ThreadPatch{AttachGen: ptr(g)}); th.AttachGen != 7 {
			t.Fatalf("AttachGen %d lowered or replaced 7: %d", g, th.AttachGen)
		}
	}
	if th, _ = updateThread(s, "t1", store.ThreadPatch{AttachGen: ptr(int64(8))}); th.AttachGen != 8 {
		t.Fatalf("AttachGen not raised to 8: %d", th.AttachGen)
	}
	if _, err := updateThread(s, "nope", store.ThreadPatch{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestThreadNames(t *testing.T) {
	s := New()
	mustCreate(t, s, agent.Thread{ID: "a1", Owner: "alice", Name: "Atlas"})
	mustCreate(t, s, agent.Thread{ID: "old", Owner: "alice", Name: "Henry", ArchivedAt: 1})

	create := []struct {
		name string
		th   agent.Thread
		want error
	}{
		{"duplicate id", agent.Thread{ID: "a1", Owner: "bob"}, store.ErrConflict},
		{"same name other case", agent.Thread{ID: "a2", Owner: "alice", Name: "ATLAS"}, store.ErrConflict},
		{"same name other owner", agent.Thread{ID: "b1", Owner: "bob", Name: "Atlas"}, nil},
		{"name only used by archived", agent.Thread{ID: "a3", Owner: "alice", Name: "henry"}, nil},
		{"unnamed", agent.Thread{ID: "a4", Owner: "alice"}, nil},
		{"second unnamed", agent.Thread{ID: "a5", Owner: "alice"}, nil},
	}
	for _, tc := range create {
		if err := s.CreateThread(ctx, tc.th); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	lookup := []struct {
		owner, name, wantID string
	}{
		{"alice", "atlas", "a1"},
		{"bob", "ATLAS", "b1"},
		{"alice", "HENRY", "a3"}, // not the archived one
		{"carol", "atlas", ""},
		{"alice", "", ""},
	}
	for _, tc := range lookup {
		th, err := s.GetThreadByName(ctx, tc.owner, tc.name)
		if tc.wantID == "" {
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s/%s: err = %v, want not found", tc.owner, tc.name, err)
			}
			continue
		}
		if err != nil || th.ID != tc.wantID {
			t.Errorf("%s/%s: got %q, %v; want %q", tc.owner, tc.name, th.ID, err, tc.wantID)
		}
	}

	// Unarchiving would make two live agents called Henry.
	if _, err := updateThread(s, "old", store.ThreadPatch{ArchivedAt: ptr(int64(0))}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("unarchive err = %v, want conflict", err)
	}
}

func TestListThreads(t *testing.T) {
	s := New()
	for _, th := range []agent.Thread{
		{ID: "a", Owner: "alice", Machine: "m1", UpdatedAt: 10},
		{ID: "b", Owner: "alice", Machine: "m2", UpdatedAt: 30},
		{ID: "c", Owner: "bob", Machine: "m1", UpdatedAt: 10},
		{ID: "d", Owner: "bob", Machine: "m1", UpdatedAt: 40, ArchivedAt: 1},
		{ID: "e", Owner: "carol", Machine: "m1", UpdatedAt: 50, SettledAt: 1},
	} {
		mustCreate(t, s, th)
	}
	cases := []struct {
		name string
		f    store.ThreadFilter
		want []string
	}{
		{"default", store.ThreadFilter{}, []string{"b", "a", "c"}},
		{"owners", store.ThreadFilter{Owners: []string{"alice"}}, []string{"b", "a"}},
		{"machine", store.ThreadFilter{Machine: "m1"}, []string{"a", "c"}},
		{"archived", store.ThreadFilter{IncludeArchived: true}, []string{"d", "b", "a", "c"}},
		{"settled", store.ThreadFilter{IncludeSettled: true, Owners: []string{"carol", "bob"}}, []string{"e", "c"}},
		{"everything", store.ThreadFilter{IncludeArchived: true, IncludeSettled: true}, []string{"e", "d", "b", "a", "c"}},
	}
	for _, tc := range cases {
		got, err := s.ListThreads(ctx, tc.f)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, th := range got {
			ids = append(ids, th.ID)
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, ids, tc.want)
		}
	}
}

func TestNextQueuedRun(t *testing.T) {
	s := newStore(t, "t1")
	if _, ok, _ := s.NextQueuedRun(ctx, "t1"); ok {
		t.Fatal("empty queue returned a run")
	}
	for _, q := range [][2]int{{1, 3}, {2, 2}, {3, 2}} {
		r, it := queuedRun("t1", q[0], q[1])
		if _, err := s.CommitBatch(ctx, "t1", store.Batch{Runs: []agent.Run{r}, Items: []agent.Item{it}}); err != nil {
			t.Fatal(err)
		}
	}
	running := agent.Run{ID: "active", ThreadID: "t1", Ordinal: 0, Status: agent.RunRunning}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Runs: []agent.Run{running}}); err != nil {
		t.Fatal(err)
	}
	r, ok, err := s.NextQueuedRun(ctx, "t1")
	if err != nil || !ok || r.ID != "r2" {
		t.Fatalf("next = %s, %v, %v; want r2 (lowest pos, then ordinal)", r.ID, ok, err)
	}
}

func TestListItemsPagingWithDuplicatePos(t *testing.T) {
	s := newStore(t, "t1", "t2")
	const n = 250
	var b store.Batch
	for i := range n {
		// Ten items share each pos; ids are not in insertion order within a pos.
		b.Items = append(b.Items, agent.Item{ID: fmt.Sprintf("i%03d", (i*37)%n), Pos: int64(i / 10)})
	}
	if _, err := s.CommitBatch(ctx, "t1", b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitBatch(ctx, "t2", store.Batch{Items: []agent.Item{{ID: "other", Pos: 3}}}); err != nil {
		t.Fatal(err)
	}

	var pages [][]agent.Item
	cursor := ""
	for {
		page, next, err := s.ListItems(ctx, "t1", 7, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page)
		if next == "" {
			break
		}
		if len(pages) > n {
			t.Fatal("paging does not terminate")
		}
		cursor = next
	}
	var all []agent.Item
	for i := len(pages) - 1; i >= 0; i-- {
		all = append(all, pages[i]...)
	}
	if len(all) != n {
		t.Fatalf("got %d items over %d pages, want %d", len(all), len(pages), n)
	}
	seen := map[string]bool{}
	for i, it := range all {
		if seen[it.ID] {
			t.Fatalf("item %s returned twice", it.ID)
		}
		seen[it.ID] = true
		if i > 0 && compareItem(all[i-1], it.Pos, it.ID) >= 0 {
			t.Fatalf("items %d and %d out of (pos, id) order: %+v %+v", i-1, i, all[i-1], it)
		}
	}
	if len(pages[0]) != 7 || pages[0][6].Pos != 24 {
		t.Fatalf("first page should be the newest 7, ascending: %+v", pages[0])
	}
	if last := pages[len(pages)-1]; len(last) != n%7 {
		t.Fatalf("oldest page has %d items, want %d", len(last), n%7)
	}

	if items, next, err := s.ListItems(ctx, "t1", 0, ""); err != nil || len(items) != n || next != "" {
		t.Fatalf("unlimited: %d items, next %q, %v", len(items), next, err)
	}
}

func TestListItemsCursorErrors(t *testing.T) {
	s := newStore(t, "t1", "t2")
	var b store.Batch
	for i := range 5 {
		b.Items = append(b.Items, agent.Item{ID: fmt.Sprint("i", i), Pos: int64(i)})
	}
	if _, err := s.CommitBatch(ctx, "t1", b); err != nil {
		t.Fatal(err)
	}
	_, next, err := s.ListItems(ctx, "t1", 2, "")
	if err != nil || next == "" {
		t.Fatalf("next = %q, %v", next, err)
	}
	for name, cur := range map[string]string{
		"other thread": next,
		"not base64":   "%%%",
		"not json":     "bm90IGpzb24",
		"empty object": "e30",
	} {
		thread := "t1"
		if name == "other thread" {
			thread = "t2"
		}
		if _, _, err := s.ListItems(ctx, thread, 2, cur); !errors.Is(err, store.ErrConflict) {
			t.Errorf("%s: err = %v, want conflict", name, err)
		}
	}
	if _, _, err := s.ListItems(ctx, "nope", 2, ""); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown thread err = %v", err)
	}
}

func TestPendingRequests(t *testing.T) {
	s := newStore(t, "t1")
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{
		{ID: "q1", Status: agent.ReqPending, CreatedAt: 2},
		{ID: "q2", Status: agent.ReqPending, CreatedAt: 1},
		{ID: "q3", Status: agent.ReqExpired},
	}}); err != nil {
		t.Fatal(err)
	}
	pending, _ := s.ListPendingRequests(ctx, "t1")
	if len(pending) != 2 || pending[0].ID != "q2" {
		t.Fatalf("pending = %+v", pending)
	}
}

// answer records an answer the way the thread manager does: the request with
// its answerer, guarded by ExpectPending, with its audit row.
func answer(s *Store, id, by string) error {
	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		Requests:      []agent.Request{{ID: id, Status: agent.ReqPending, AnsweredBy: by}},
		ExpectPending: []string{id},
		Audit:         []store.AuditEntry{{Action: "request.allow", Actor: by, Target: id}},
	})
	return err
}

func TestExpectPendingRace(t *testing.T) {
	s := newStore(t, "t1")
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{{ID: "q1", Status: agent.ReqPending}}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 50)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = answer(s, "q1", fmt.Sprint("user", i))
		}()
	}
	wg.Wait()
	winners := 0
	for i, err := range results {
		switch {
		case err == nil:
			winners++
			if q, _ := s.GetRequest(ctx, "q1"); q.AnsweredBy != fmt.Sprint("user", i) {
				t.Fatalf("winner user%d, stored %q", i, q.AnsweredBy)
			}
		case !errors.Is(err, store.ErrConflict):
			t.Fatalf("loser %d: %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d winners, want exactly 1", winners)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 1 {
		t.Fatalf("%d audit rows, want the winner's only", len(a))
	}
}

func TestEvents(t *testing.T) {
	s := newStore(t, "t1", "t2")
	for i, th := range []string{"t1", "t2", "t1", "t1"} {
		ev, err := s.AppendEvent(ctx, agent.Event{ThreadID: th, Kind: agent.EventItem, Payload: json.RawMessage("0123456789"), At: int64(i * 10)})
		if err != nil || ev.Seq != int64(i+1) {
			t.Fatalf("append %d: %+v, %v", i, ev, err)
		}
	}
	if th := mustThread(t, s, "t1"); th.LastSeq != 4 {
		t.Fatalf("LastSeq = %d", th.LastSeq)
	}
	if _, err := s.AppendEvent(ctx, agent.Event{ThreadID: "nope"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown thread err = %v", err)
	}

	cases := []struct {
		name               string
		thread             string
		after              int64
		maxCount, maxBytes int
		wantSeqs           []int64
		wantOutcome        store.ReplayOutcome
	}{
		{"one thread", "t1", 0, 10, 1000, []int64{1, 3, 4}, store.ReplayOK},
		{"after", "t1", 1, 10, 1000, []int64{3, 4}, store.ReplayOK},
		{"all threads", "", 1, 10, 1000, []int64{2, 3, 4}, store.ReplayOK},
		{"exact count", "t1", 0, 3, 30, []int64{1, 3, 4}, store.ReplayOK},
		{"count overflow", "t1", 0, 2, 1000, nil, store.ReplayOverflow},
		{"bytes overflow", "", 0, 10, 39, nil, store.ReplayOverflow},
		{"nothing new", "t1", 4, 1, 1, nil, store.ReplayOK},
	}
	for _, tc := range cases {
		evs, outcome, err := s.ListEventsAfter(ctx, tc.thread, tc.after, tc.maxCount, tc.maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		var seqs []int64
		for _, ev := range evs {
			seqs = append(seqs, ev.Seq)
		}
		if outcome != tc.wantOutcome || !slices.Equal(seqs, tc.wantSeqs) {
			t.Errorf("%s: seqs %v outcome %v; want %v %v", tc.name, seqs, outcome, tc.wantSeqs, tc.wantOutcome)
		}
	}

	if n, err := s.PruneEventsBefore(ctx, 20); err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2", n, err)
	}
	if evs, _, _ := s.ListEventsAfter(ctx, "", 2, 0, 0); len(evs) != 2 || evs[0].Seq != 3 {
		t.Fatalf("after prune: %+v", evs)
	}
	if ev, _ := s.AppendEvent(ctx, agent.Event{ThreadID: "t2"}); ev.Seq != 5 {
		t.Fatalf("seq after prune = %d, want 5", ev.Seq)
	}
}

func TestReplayOutcomes(t *testing.T) {
	s := newStore(t, "t1", "t2")
	for i, th := range []string{"t1", "t1", "t2", "t1", "t1"} {
		if _, err := s.AppendEvent(ctx, agent.Event{ThreadID: th, Payload: json.RawMessage(`"x"`), At: int64(i * 10)}); err != nil {
			t.Fatal(err)
		}
	}
	// Events 1, 2 (t1) and 3 (t2) are older than 30: t1 is pruned through 2,
	// t2 through 3.
	if n, err := s.PruneEventsBefore(ctx, 30); err != nil || n != 3 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	cases := []struct {
		name        string
		thread      string
		after       int64
		maxCount    int
		wantSeqs    []int64
		wantOutcome store.ReplayOutcome
	}{
		{"cursor below the mark", "t1", 1, 0, nil, store.ReplayPruned},
		{"cursor at zero", "t1", 0, 0, nil, store.ReplayPruned},
		{"cursor exactly at the mark", "t1", 2, 0, []int64{4, 5}, store.ReplayOK},
		{"cursor above the mark", "t1", 4, 0, []int64{5}, store.ReplayOK},
		{"current cursor: empty, not pruned", "t1", 5, 0, nil, store.ReplayOK},
		{"overflow above the mark", "t1", 2, 1, nil, store.ReplayOverflow},
		{"pruned wins over overflow", "t1", 0, 1, nil, store.ReplayPruned},
		{"other thread's mark", "t2", 2, 0, nil, store.ReplayPruned},
		{"other thread at its mark", "t2", 3, 0, nil, store.ReplayOK},
		{"all threads use the highest mark", "", 2, 0, nil, store.ReplayPruned},
		{"all threads at the highest mark", "", 3, 0, []int64{4, 5}, store.ReplayOK},
	}
	for _, tc := range cases {
		evs, outcome, err := s.ListEventsAfter(ctx, tc.thread, tc.after, tc.maxCount, 0)
		if err != nil {
			t.Fatal(err)
		}
		var seqs []int64
		for _, ev := range evs {
			seqs = append(seqs, ev.Seq)
		}
		if outcome != tc.wantOutcome || !slices.Equal(seqs, tc.wantSeqs) {
			t.Errorf("%s: seqs %v outcome %v; want %v %v", tc.name, seqs, outcome, tc.wantSeqs, tc.wantOutcome)
		}
	}
	// A second prune that removes nothing older keeps the mark.
	if _, err := s.PruneEventsBefore(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, outcome, _ := s.ListEventsAfter(ctx, "t1", 1, 0, 0); outcome != store.ReplayPruned {
		t.Fatalf("mark lost: %v", outcome)
	}
	// Deleting the thread forgets its mark with its events.
	if err := s.DeleteThread(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, outcome, _ := s.ListEventsAfter(ctx, "t1", 0, 0, 0); outcome != store.ReplayOK {
		t.Fatalf("deleted thread: %v", outcome)
	}
}

func TestOutbox(t *testing.T) {
	s := newStore(t, "t1", "t2")
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}, {ID: "o2"}, {ID: "o3"}, {ID: "o4"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitBatch(ctx, "t2", store.Batch{Outbox: []store.OutboxEntry{{ID: "x1"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
		{ID: "o2", State: store.OutboxSent, SentSeq: 42},
		{ID: "o3", State: store.OutboxUndeliverable, Reason: "stale_process"},
		{ID: "o4", State: store.OutboxUnknown},
	}}); err != nil {
		t.Fatal(err)
	}
	pending, _ := s.PendingOutbox(ctx, "t1")
	if len(pending) != 1 || pending[0].ID != "o1" {
		t.Fatalf("pending = %+v", pending)
	}
	all := outbox(t, s, "t1")
	want := []struct {
		id, state string
		seq       int64
	}{{"o1", store.OutboxPending, 0}, {"o2", store.OutboxSent, 42}, {"o3", store.OutboxUndeliverable, 0}, {"o4", store.OutboxUnknown, 0}}
	if len(all) != len(want) {
		t.Fatalf("outbox = %+v", all)
	}
	for i, w := range want {
		if all[i].ID != w.id || all[i].State != w.state || all[i].SentSeq != w.seq {
			t.Errorf("row %d = %+v, want %+v", i, all[i], w)
		}
	}
	if all[2].Reason != "stale_process" {
		t.Fatalf("reason = %q", all[2].Reason)
	}
	if x := outbox(t, s, "t2"); len(x) != 1 || x[0].State != store.OutboxPending {
		t.Fatalf("other thread = %+v", x)
	}
	// An unknown id, alone or next to a valid change, applies nothing.
	_, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
		{ID: "o1", State: store.OutboxSent, SentSeq: 1},
		{ID: "nope", State: store.OutboxSent, SentSeq: 1},
	}})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if p, _ := s.PendingOutbox(ctx, "t1"); len(p) != 1 || p[0].ID != "o1" {
		t.Fatalf("a failed batch changed a row: %+v", p)
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{{ID: "o1", State: store.OutboxPending}}}); err == nil {
		t.Fatal("a row was set back to pending")
	}
}

func TestReceipts(t *testing.T) {
	s := New()
	first := store.Receipt{Principal: "alice", ClientID: "c1", PayloadHash: "h1", ResultJSON: []byte(`{"ok":1}`), CreatedAt: 10}
	if _, found, err := s.GetReceipt(ctx, "alice", "c1"); found || err != nil {
		t.Fatalf("before any put: %v %v", found, err)
	}
	stored, existed, err := s.PutReceipt(ctx, first)
	if err != nil || existed || string(stored.ResultJSON) != `{"ok":1}` {
		t.Fatalf("first put: %+v %v %v", stored, existed, err)
	}
	if got, found, err := s.GetReceipt(ctx, "alice", "c1"); !found || err != nil || got.PayloadHash != "h1" || string(got.ResultJSON) != `{"ok":1}` {
		t.Fatalf("get: %+v %v %v", got, found, err)
	}
	if _, found, _ := s.GetReceipt(ctx, "bob", "c1"); found {
		t.Fatal("receipts are per principal")
	}
	retry := first
	retry.ResultJSON = []byte(`{"ok":2}`)
	stored, existed, err = s.PutReceipt(ctx, retry)
	if err != nil || !existed || string(stored.ResultJSON) != `{"ok":1}` {
		t.Fatalf("same payload: %+v %v %v; want the stored receipt", stored, existed, err)
	}
	clash := first
	clash.PayloadHash = "h2"
	if _, existed, err = s.PutReceipt(ctx, clash); !existed || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("different payload: existed %v err %v", existed, err)
	}
	other := first
	other.Principal = "bob"
	other.CreatedAt = 30
	if _, existed, err = s.PutReceipt(ctx, other); existed || err != nil {
		t.Fatalf("other principal: existed %v err %v", existed, err)
	}
	if n, _ := s.PruneReceiptsBefore(ctx, 20); n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	if _, existed, _ = s.PutReceipt(ctx, clash); existed {
		t.Fatal("pruned receipt still present")
	}
}

func TestAudit(t *testing.T) {
	s := New()
	mustCreate(t, s, agent.Thread{ID: "ta", Owner: "alice"})
	mustCreate(t, s, agent.Thread{ID: "tb", Owner: "bob"})
	for i, th := range []string{"ta", "tb", "", "ta", "ta", "gone"} {
		if err := s.AppendAudit(ctx, store.AuditEntry{At: int64(i), ThreadID: th, Action: fmt.Sprint("a", i)}); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		f    store.AuditFilter
		want []string
	}{
		{"all", store.AuditFilter{}, []string{"a0", "a1", "a2", "a3", "a4", "a5"}},
		{"thread", store.AuditFilter{ThreadID: "ta"}, []string{"a0", "a3", "a4"}},
		{"since", store.AuditFilter{SinceMs: 3}, []string{"a3", "a4", "a5"}},
		{"limit keeps newest", store.AuditFilter{Limit: 2}, []string{"a4", "a5"}},
		{"owner", store.AuditFilter{Owner: "alice"}, []string{"a0", "a3", "a4"}},
		{"owner bob", store.AuditFilter{Owner: "bob"}, []string{"a1"}},
		{"combined", store.AuditFilter{Owner: "alice", SinceMs: 1, Limit: 1}, []string{"a4"}},
	}
	for _, tc := range cases {
		got, err := s.ListAudit(ctx, tc.f)
		if err != nil {
			t.Fatal(err)
		}
		var acts []string
		for _, e := range got {
			acts = append(acts, e.Action)
		}
		if !slices.Equal(acts, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, acts, tc.want)
		}
	}
}

func TestPolicyVersion(t *testing.T) {
	s := New()
	if v, _ := s.PolicyVersion(ctx); v != 1 {
		t.Fatalf("initial = %d", v)
	}
	for want := int64(2); want <= 4; want++ {
		if v, _ := s.BumpPolicyVersion(ctx); v != want {
			t.Fatalf("bump = %d, want %d", v, want)
		}
	}
	if v, _ := s.PolicyVersion(ctx); v != 4 {
		t.Fatalf("after bumps = %d", v)
	}
}

func TestClaimMachineAccount(t *testing.T) {
	s := New()
	steps := []struct {
		machine, user, owner, wantCur string
		wantClaimed                   bool
	}{
		{"m1", "dev", "alice", "alice", true},
		{"m1", "dev", "alice", "alice", true},
		{"m1", "dev", "bob", "alice", false},
		{"m1", "ops", "bob", "bob", true},
		{"m2", "dev", "bob", "bob", true},
	}
	for _, st := range steps {
		cur, claimed, err := s.ClaimMachineAccount(ctx, st.machine, st.user, st.owner)
		if err != nil || cur != st.wantCur || claimed != st.wantClaimed {
			t.Errorf("%s/%s by %s: %q %v %v; want %q %v", st.machine, st.user, st.owner, cur, claimed, err, st.wantCur, st.wantClaimed)
		}
	}
	if _, _, err := s.ClaimMachineAccount(ctx, "m3", "dev", ""); err == nil {
		t.Error("empty owner accepted")
	}
}

func TestClaimMachineAccountRace(t *testing.T) {
	s := New()
	var wg sync.WaitGroup
	currents := make([]string, 50)
	claimed := make([]bool, 50)
	for i := range currents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cur, ok, err := s.ClaimMachineAccount(ctx, "m1", "dev", fmt.Sprint("owner", i))
			if err != nil {
				t.Error(err)
			}
			currents[i], claimed[i] = cur, ok
		}()
	}
	wg.Wait()
	winner := ""
	for i, ok := range claimed {
		if ok {
			if winner != "" {
				t.Fatalf("both %s and owner%d claimed", winner, i)
			}
			winner = fmt.Sprint("owner", i)
		}
	}
	if winner == "" {
		t.Fatal("nobody claimed")
	}
	for i, cur := range currents {
		if cur != winner {
			t.Fatalf("owner%d saw holder %q, want %q", i, cur, winner)
		}
	}
}

func TestAttachments(t *testing.T) {
	s := New()
	a := agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: "a1", Name: "x.png"}, ThreadID: "t1", Owner: "alice"}
	if err := s.CreateAttachment(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAttachment(ctx, a); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate err = %v", err)
	}
	if err := s.MarkAttachmentSent(ctx, "a1", "/tmp/x.png"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAttachment(ctx, "a1")
	if err != nil || !got.Sent || got.RemotePath != "/tmp/x.png" || got.Name != "x.png" {
		t.Fatalf("attachment = %+v, %v", got, err)
	}
	if _, err := s.GetAttachment(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("get unknown err = %v", err)
	}
	if err := s.MarkAttachmentSent(ctx, "nope", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("mark unknown err = %v", err)
	}
}

func TestAgentMessages(t *testing.T) {
	s := New()
	msgs := []agent.AgentMessage{
		{ID: "m1", RequestKey: "k1", FromThread: "a", ToThread: "b", State: agent.MsgQueued, CreatedAt: 20},
		{ID: "m2", FromThread: "c", ToThread: "b", State: agent.MsgDelivered, CreatedAt: 10},
		{ID: "m3", FromThread: "b", ToThread: "a", State: agent.MsgReplied, CreatedAt: 30},
		{ID: "m4", FromThread: "a", ToThread: "b", State: agent.MsgFailed, CreatedAt: 5},
	}
	for _, m := range msgs {
		if _, created, err := s.CreateAgentMessage(ctx, m); err != nil || !created {
			t.Fatalf("create %s: %v %v", m.ID, created, err)
		}
	}
	got, created, err := s.CreateAgentMessage(ctx, agent.AgentMessage{ID: "m9", RequestKey: "k1", Text: "retry"})
	if err != nil || created || got.ID != "m1" {
		t.Fatalf("idempotent create: %+v %v %v", got, created, err)
	}
	if _, err := s.GetAgentMessage(ctx, "m9"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retry created a row: %v", err)
	}
	if _, _, err := s.CreateAgentMessage(ctx, agent.AgentMessage{ID: "m2"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate id err = %v", err)
	}

	open, _ := s.ListOpenAgentMessages(ctx, "b")
	if len(open) != 2 || open[0].ID != "m2" || open[1].ID != "m1" {
		t.Fatalf("open = %+v", open)
	}
	upd := msgs[0]
	upd.State, upd.ReplyText = agent.MsgReplied, "done"
	if err := s.UpdateAgentMessage(ctx, upd); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetAgentMessage(ctx, "m1"); m.State != agent.MsgReplied || m.ReplyText != "done" {
		t.Fatalf("updated = %+v", m)
	}
	if open, _ = s.ListOpenAgentMessages(ctx, "b"); len(open) != 1 {
		t.Fatalf("open after reply = %+v", open)
	}
	if err := s.UpdateAgentMessage(ctx, agent.AgentMessage{ID: "nope"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update unknown err = %v", err)
	}
	if err := s.UpdateAgentMessage(ctx, agent.AgentMessage{ID: "m2", RequestKey: "k1"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("update to taken key err = %v", err)
	}

	for _, tc := range []struct {
		a, b  string
		since int64
		want  int
	}{{"a", "b", 0, 3}, {"b", "a", 0, 3}, {"a", "b", 10, 2}, {"a", "c", 0, 0}, {"b", "c", 10, 1}} {
		if n, _ := s.CountPairMessagesSince(ctx, tc.a, tc.b, tc.since); n != tc.want {
			t.Errorf("count %s-%s since %d = %d, want %d", tc.a, tc.b, tc.since, n, tc.want)
		}
	}
}

func TestReadSeqs(t *testing.T) {
	s := newStore(t, "t1", "t2")
	for _, m := range []struct {
		th  string
		seq int64
	}{{"t1", 5}, {"t1", 3}, {"t2", 1}} {
		if err := s.MarkRead(ctx, m.th, "alice", m.seq); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetReadSeqs(ctx, "alice")
	if got["t1"] != 5 || got["t2"] != 1 {
		t.Fatalf("reads = %v; a mark must not move backwards", got)
	}
	if got, _ = s.GetReadSeqs(ctx, "bob"); got == nil || len(got) != 0 {
		t.Fatalf("bob = %v", got)
	}
	if err := s.MarkRead(ctx, "nope", "alice", 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown thread err = %v", err)
	}
}

func TestDeleteThread(t *testing.T) {
	s := newStore(t, "t1", "t2")
	for _, th := range []string{"t1", "t2"} {
		if _, err := s.CommitBatch(ctx, th, store.Batch{
			Items:    []agent.Item{{ID: th + "-i"}},
			Requests: []agent.Request{{ID: th + "-q", Status: agent.ReqPending}},
			Runs:     []agent.Run{{ID: th + "-r", Ordinal: 1, Status: agent.RunQueued, QueuePos: 1}},
			Events:   []agent.Event{{Kind: agent.EventItem}},
			Outbox:   []store.OutboxEntry{{ID: th + "-o"}},
			Audit:    []store.AuditEntry{{ThreadID: th}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: th + "-a"}, ThreadID: th}); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkRead(ctx, th, "alice", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteThread(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	gone := map[string]error{}
	_, gone["thread"] = s.GetThread(ctx, "t1")
	_, gone["item"] = s.GetItem(ctx, "t1-i")
	_, gone["request"] = s.GetRequest(ctx, "t1-q")
	_, gone["run"] = s.GetRun(ctx, "t1-r")
	_, gone["attachment"] = s.GetAttachment(ctx, "t1-a")
	for what, err := range gone {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s survived: %v", what, err)
		}
	}
	if ob := outbox(t, s, "t1"); len(ob) != 0 {
		t.Errorf("outbox survived: %+v", ob)
	}
	if _, err := s.CommitBatch(ctx, "t2", store.Batch{OutboxStates: []store.OutboxState{{ID: "t1-o", State: store.OutboxSent}}}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted outbox row still addressable: %v", err)
	}
	if evs, _, _ := s.ListEventsAfter(ctx, "", 0, 0, 0); len(evs) != 1 || evs[0].ThreadID != "t2" {
		t.Errorf("events = %+v", evs)
	}
	if reads, _ := s.GetReadSeqs(ctx, "alice"); len(reads) != 1 {
		t.Errorf("reads = %v", reads)
	}
	if _, err := s.GetItem(ctx, "t2-i"); err != nil {
		t.Errorf("other thread's item deleted: %v", err)
	}
	if a, _ := s.ListAudit(ctx, store.AuditFilter{}); len(a) != 2 {
		t.Errorf("audit is append-only, got %d entries", len(a))
	}
	if err := s.DeleteThread(ctx, "t1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete err = %v", err)
	}
}

func TestCopyIsolation(t *testing.T) {
	s := newStore(t, "t1")
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	item := agent.Item{ID: "i1", Payload: raw(`{"text":"orig"}`)}
	req := agent.Request{ID: "q1", Status: agent.ReqPending, Payload: raw(`"orig"`), Answer: raw(`"orig"`)}
	run := agent.Run{ID: "r1", Ordinal: 1, Output: raw(`"orig"`), Usage: raw(`"orig"`), OutputSchema: raw(`"orig"`), Failure: &agent.Failure{Message: "orig"}}
	ev := agent.Event{Payload: raw(`"orig"`)}
	ob := store.OutboxEntry{ID: "o1", Line: []byte(`"orig"`), Redact: []string{"orig"}}
	evs, err := s.CommitBatch(ctx, "t1", store.Batch{Items: []agent.Item{item}, Requests: []agent.Request{req}, Runs: []agent.Run{run}, Events: []agent.Event{ev}, Outbox: []store.OutboxEntry{ob}})
	if err != nil {
		t.Fatal(err)
	}
	msg := agent.AgentMessage{ID: "m1", ToThread: "t1", State: agent.MsgQueued, ReplyJSON: raw(`"orig"`), OutputSchema: raw(`"orig"`)}
	if _, _, err := s.CreateAgentMessage(ctx, msg); err != nil {
		t.Fatal(err)
	}
	rc := store.Receipt{Principal: "p", ClientID: "c", ResultJSON: []byte(`"orig"`)}
	if _, _, err := s.PutReceipt(ctx, rc); err != nil {
		t.Fatal(err)
	}

	// Scribble over the inputs the caller still holds.
	scribble := func(bs ...[]byte) {
		for _, b := range bs {
			for i := range b {
				b[i] = 'X'
			}
		}
	}
	scribble(item.Payload, req.Payload, req.Answer, run.Output, run.Usage, run.OutputSchema, ev.Payload, ob.Line, msg.ReplyJSON, msg.OutputSchema, rc.ResultJSON)
	run.Failure.Message, ob.Redact[0] = "X", "X"

	// And over everything the store hands out.
	gi, _ := s.GetItem(ctx, "i1")
	gq, _ := s.GetRequest(ctx, "q1")
	gr, _ := s.GetRun(ctx, "r1")
	ge, _, _ := s.ListEventsAfter(ctx, "", 0, 0, 0)
	gp, _ := s.PendingOutbox(ctx, "t1")
	gm, _ := s.GetAgentMessage(ctx, "m1")
	grc, _, _ := s.PutReceipt(ctx, rc)
	ggr, _, _ := s.GetReceipt(ctx, "p", "c")
	glo := outbox(t, s, "t1")
	page, _, _ := s.ListItems(ctx, "t1", 10, "")
	runs, _ := s.ListRuns(ctx, "t1")
	scribble(gi.Payload, gq.Payload, gq.Answer, gr.Output, gr.Usage, gr.OutputSchema, ge[0].Payload, evs[0].Payload,
		gp[0].Line, gm.ReplyJSON, gm.OutputSchema, grc.ResultJSON, page[0].Payload, runs[0].Output, ggr.ResultJSON, glo[0].Line)
	gr.Failure.Message, gp[0].Redact[0], runs[0].Failure.Message, glo[0].Redact[0] = "X", "X", "X", "X"

	gi, _ = s.GetItem(ctx, "i1")
	gq, _ = s.GetRequest(ctx, "q1")
	gr, _ = s.GetRun(ctx, "r1")
	ge, _, _ = s.ListEventsAfter(ctx, "", 0, 0, 0)
	all := outbox(t, s, "t1")
	gm, _ = s.GetAgentMessage(ctx, "m1")
	grc, _, _ = s.PutReceipt(ctx, rc)
	checks := map[string]string{
		"request payload": string(gq.Payload),
		"request answer":  string(gq.Answer),
		"run output":      string(gr.Output),
		"run usage":       string(gr.Usage),
		"run schema":      string(gr.OutputSchema),
		"run failure":     `"` + gr.Failure.Message + `"`,
		"event payload":   string(ge[0].Payload),
		"outbox line":     string(all[0].Line),
		"outbox redact":   `"` + all[0].Redact[0] + `"`,
		"message reply":   string(gm.ReplyJSON),
		"message schema":  string(gm.OutputSchema),
		"receipt result":  string(grc.ResultJSON),
	}
	if string(gi.Payload) != `{"text":"orig"}` {
		t.Errorf("item payload changed: %s", gi.Payload)
	}
	for what, got := range checks {
		if got != `"orig"` {
			t.Errorf("%s changed: %s", what, got)
		}
	}
}

func TestSnapshotMatchesListItems(t *testing.T) {
	s := newStore(t, "t1", "t2", "empty")
	const n = 53
	var b store.Batch
	for i := range n {
		// Several items share each pos, ids out of insertion order.
		b.Items = append(b.Items, agent.Item{ID: fmt.Sprintf("i%03d", (i*17)%n), Pos: int64(i / 4)})
	}
	b.Runs = []agent.Run{{ID: "rb", Ordinal: 2}, {ID: "ra", Ordinal: 1}}
	b.Requests = []agent.Request{
		{ID: "q1", Status: agent.ReqPending, CreatedAt: 2},
		{ID: "q2", Status: agent.ReqPending, CreatedAt: 1},
		{ID: "q3", Status: agent.ReqResolved},
	}
	b.Events = []agent.Event{{Kind: agent.EventItem}, {Kind: agent.EventRun}}
	if _, err := s.CommitBatch(ctx, "t1", b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitBatch(ctx, "t2", store.Batch{Items: []agent.Item{{ID: "other", Pos: 3}}, Runs: []agent.Run{{ID: "rx", Ordinal: 1}}}); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{-1, 0, 1, 4, 7, n - 1, n, n + 10} {
		snap, err := s.Snapshot(ctx, "t1", limit)
		if err != nil {
			t.Fatal(err)
		}
		page, next, err := s.ListItems(ctx, "t1", limit, "")
		if err != nil {
			t.Fatal(err)
		}
		if snap.HistoryCursor != next {
			t.Errorf("limit %d: cursor %q, ListItems next %q", limit, snap.HistoryCursor, next)
		}
		if limit > 0 && limit < n && next == "" {
			t.Errorf("limit %d: no cursor although older items exist", limit)
		}
		if len(snap.Items) != len(page) {
			t.Fatalf("limit %d: %d items, ListItems %d", limit, len(snap.Items), len(page))
		}
		for i := range page {
			if snap.Items[i].ID != page[i].ID {
				t.Fatalf("limit %d: item %d is %s, ListItems %s", limit, i, snap.Items[i].ID, page[i].ID)
			}
		}
	}
	snap, _ := s.Snapshot(ctx, "t1", 0)
	if len(snap.Items) != n {
		t.Fatalf("unlimited snapshot has %d items, want %d", len(snap.Items), n)
	}
	if len(snap.Runs) != 2 || snap.Runs[0].ID != "ra" || snap.Runs[1].ID != "rb" {
		t.Fatalf("runs = %+v, want ra, rb by ordinal", snap.Runs)
	}
	if len(snap.Requests) != 2 || snap.Requests[0].ID != "q2" || snap.Requests[1].ID != "q1" {
		t.Fatalf("requests = %+v, want pending q2, q1", snap.Requests)
	}
	if snap.Thread.ID != "t1" || snap.Seq != snap.Thread.LastSeq {
		t.Fatalf("thread %+v, seq %d", snap.Thread, snap.Seq)
	}

	empty, err := s.Snapshot(ctx, "empty", 10)
	if err != nil || empty.Seq != 0 || len(empty.Items) != 0 || len(empty.Runs) != 0 || len(empty.Requests) != 0 || empty.HistoryCursor != "" {
		t.Fatalf("empty thread snapshot = %+v, %v", empty, err)
	}
}

func TestSnapshotSeq(t *testing.T) {
	s := newStore(t, "t1", "t2")
	var last agent.Event
	for i := range 3 {
		evs, err := s.CommitBatch(ctx, "t1", store.Batch{Events: []agent.Event{{Kind: agent.EventItem}, {Kind: agent.EventItem}}})
		if err != nil {
			t.Fatal(err)
		}
		last = evs[len(evs)-1]
		// Events of another thread advance the global seq but not t1's.
		if _, err := s.CommitBatch(ctx, "t2", store.Batch{Events: []agent.Event{{Kind: agent.EventItem}}}); err != nil {
			t.Fatal(err)
		}
		snap, err := s.Snapshot(ctx, "t1", 0)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Seq != last.Seq {
			t.Fatalf("round %d: snapshot seq %d, last t1 event seq %d", i, snap.Seq, last.Seq)
		}
	}
}

func TestSnapshotConsistentUnderConcurrentCommits(t *testing.T) {
	s := newStore(t, "t1")
	const writers, perWriter, readers = 8, 50, 8
	var wg sync.WaitGroup
	done := make(chan struct{})
	var snaps []store.Snapshot
	var smu sync.Mutex
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perWriter {
				_, err := s.CommitBatch(ctx, "t1", store.Batch{
					Items:  []agent.Item{{ID: fmt.Sprintf("w%d-%d", w, i), Pos: int64(i)}},
					Events: []agent.Event{{Kind: agent.EventItem}},
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	var rwg sync.WaitGroup
	for range readers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for {
				snap, err := s.Snapshot(ctx, "t1", 0)
				if err != nil {
					t.Error(err)
					return
				}
				smu.Lock()
				snaps = append(snaps, snap)
				smu.Unlock()
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	wg.Wait()
	close(done)
	rwg.Wait()

	evs, _, err := s.ListEventsAfter(ctx, "t1", 0, 0, 0)
	if err != nil || len(evs) != writers*perWriter {
		t.Fatalf("%d events, %v", len(evs), err)
	}
	if len(snaps) == 0 {
		t.Fatal("no snapshots taken")
	}
	for _, snap := range snaps {
		upTo := 0
		for _, ev := range evs {
			if ev.Seq <= snap.Seq {
				upTo++
			}
		}
		if len(snap.Items) != upTo {
			t.Fatalf("torn snapshot: %d items but %d events with seq <= %d", len(snap.Items), upTo, snap.Seq)
		}
	}
}

func TestSnapshotCopyIsolation(t *testing.T) {
	s := newStore(t, "t1")
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{
		Items:    []agent.Item{{ID: "i1", Payload: raw(`"orig"`)}},
		Requests: []agent.Request{{ID: "q1", Status: agent.ReqPending, Payload: raw(`"orig"`), Answer: raw(`"orig"`)}},
		Runs:     []agent.Run{{ID: "r1", Ordinal: 1, Output: raw(`"orig"`), Failure: &agent.Failure{Message: "orig"}}},
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx, "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{snap.Items[0].Payload, snap.Requests[0].Payload, snap.Requests[0].Answer, snap.Runs[0].Output} {
		for i := range b {
			b[i] = 'X'
		}
	}
	snap.Runs[0].Failure.Message = "X"
	snap.Thread.Title = "X"
	snap.Items[0].ID = "X"

	again, _ := s.Snapshot(ctx, "t1", 0)
	checks := map[string]string{
		"item payload":    string(again.Items[0].Payload),
		"request payload": string(again.Requests[0].Payload),
		"request answer":  string(again.Requests[0].Answer),
		"run output":      string(again.Runs[0].Output),
		"run failure":     `"` + again.Runs[0].Failure.Message + `"`,
	}
	for what, got := range checks {
		if got != `"orig"` {
			t.Errorf("%s changed: %s", what, got)
		}
	}
	if again.Items[0].ID != "i1" || mustThread(t, s, "t1").Title != "" {
		t.Errorf("stored rows changed through a snapshot")
	}
}

func TestSnapshotUnknownThread(t *testing.T) {
	s := newStore(t, "t1")
	if _, err := s.Snapshot(ctx, "nope", 10); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
}

// A batch with a commit-boundary deadline commits while the store's clock is
// at or before it, and is refused whole one millisecond later: no row, no
// event, no receipt, no outbox row.
func TestNotAfterIsCheckedAtTheCommit(t *testing.T) {
	s := newStore(t, "t1")
	var now int64 = 1_000
	var mu sync.Mutex
	s.SetNow(func() int64 { mu.Lock(); defer mu.Unlock(); return now })
	batch := func(id string) store.Batch {
		return store.Batch{
			NotAfter: 1_000,
			Items:    []agent.Item{{ID: "i-" + id, Type: agent.ItemUserMessage, Pos: 1, Payload: json.RawMessage(`{}`)}},
			Events:   []agent.Event{{ThreadID: "t1", Kind: agent.EventItem, Payload: json.RawMessage(`{}`)}},
			Outbox:   []store.OutboxEntry{{ID: "ob-" + id, Kind: "respond"}},
			Receipt:  &store.Receipt{Principal: "alice", ClientID: id, PayloadHash: "h", ResultJSON: json.RawMessage(`{"ok":true}`)},
		}
	}
	if _, err := s.CommitBatch(ctx, "t1", batch("equal")); err != nil {
		t.Fatalf("at the deadline: %v", err)
	}
	mu.Lock()
	now = 1_001
	mu.Unlock()
	seqBefore := mustThread(t, s, "t1").LastSeq
	_, err := s.CommitBatch(ctx, "t1", batch("late"))
	if !errors.Is(err, store.ErrExpired) || errors.Is(err, store.ErrConflict) {
		t.Fatalf("one ms late: err = %v, want ErrExpired only", err)
	}
	if _, err := s.GetItem(ctx, "i-late"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the item was written: %v", err)
	}
	if _, found, _ := s.GetReceipt(ctx, "alice", "late"); found {
		t.Fatal("the receipt was stored")
	}
	rows, _ := s.ListOutbox(ctx, "t1")
	for _, r := range rows {
		if r.ID == "ob-late" {
			t.Fatal("the outbox row was stored")
		}
	}
	if got := mustThread(t, s, "t1").LastSeq; got != seqBefore {
		t.Fatalf("an event was appended: seq %d -> %d", seqBefore, got)
	}
	// No deadline: the clock does not matter.
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Events: []agent.Event{{ThreadID: "t1", Kind: agent.EventItem, Payload: json.RawMessage(`{}`)}}}); err != nil {
		t.Fatal(err)
	}
}

// The clock is read again just before the batch is applied: a deadline that
// passes after the first check refuses the whole batch.
func TestNotAfterIsCheckedAgainJustBeforeTheApply(t *testing.T) {
	s := newStore(t, "t1")
	var mu sync.Mutex
	reads := 0
	s.SetNow(func() int64 {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads == 1 {
			return 999
		}
		return 1_001
	})
	seqBefore := mustThread(t, s, "t1").LastSeq
	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		NotAfter: 1_000,
		Items:    []agent.Item{{ID: "i-late", Type: agent.ItemUserMessage, Pos: 1, Payload: json.RawMessage(`{}`)}},
		Events:   []agent.Event{{ThreadID: "t1", Kind: agent.EventItem, Payload: json.RawMessage(`{}`)}},
		Outbox:   []store.OutboxEntry{{ID: "ob-late", Kind: "respond"}},
		Receipt:  &store.Receipt{Principal: "alice", ClientID: "late", PayloadHash: "h", ResultJSON: json.RawMessage(`{"ok":true}`)},
	})
	if !errors.Is(err, store.ErrExpired) {
		t.Fatalf("err = %v, want ErrExpired", err)
	}
	if reads != 2 {
		t.Fatalf("the clock was read %d times, want 2", reads)
	}
	if _, err := s.GetItem(ctx, "i-late"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the item was written: %v", err)
	}
	if _, found, _ := s.GetReceipt(ctx, "alice", "late"); found {
		t.Fatal("the receipt was stored")
	}
	if rows, _ := s.ListOutbox(ctx, "t1"); len(rows) != 0 {
		t.Fatalf("the outbox row was stored: %v", rows)
	}
	if got := mustThread(t, s, "t1").LastSeq; got != seqBefore {
		t.Fatalf("an event was appended: seq %d -> %d", seqBefore, got)
	}
}

// The authorisation an outbox row was decided under (12 T7) is kept with it
// through a state change, as SQLite keeps it; a row written without it reads
// as authority unknown.
func TestOutboxAuthorityRoundTrip(t *testing.T) {
	s := newStore(t, "t1")
	person := store.OutboxEntry{
		ID: "o-person", Kind: "respond", RequestID: "q1", Line: []byte(`{}`),
		Authority: store.AuthorityPerson, Policy: 7, Login: "alice", Node: "n-phone", NotAfter: 1234,
	}
	bare := store.OutboxEntry{ID: "o-bare", Kind: "init", Line: []byte(`{}`)}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{person, bare}}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingOutbox(ctx, "t1")
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	p, b := pending[0], pending[1]
	if p.Authority != store.AuthorityPerson || p.Policy != 7 || p.Login != "alice" || p.Node != "n-phone" || p.NotAfter != 1234 {
		t.Fatalf("the person row: %+v", p)
	}
	if b.Authority != store.AuthorityUnknown || b.Policy != 0 || b.Login != "" || b.Node != "" || b.NotAfter != 0 {
		t.Fatalf("a row written without its authorisation: %+v", b)
	}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
		{ID: "o-person", State: store.OutboxUndeliverable, Reason: "withdrawn"},
	}}); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListOutbox(ctx, "t1")
	if err != nil || len(all) != 2 {
		t.Fatalf("all: %+v, %v", all, err)
	}
	if p := all[0]; p.State != store.OutboxUndeliverable || p.Authority != store.AuthorityPerson || p.Policy != 7 || p.NotAfter != 1234 || p.Login != "alice" {
		t.Fatalf("the person row after its state change: %+v", p)
	}
}

// A run keeps the authorisation it was asked for under (agent.Run Decider);
// an update never changes it, as in SQLite.
func TestRunDeciderRoundTripAndWriteOnce(t *testing.T) {
	s := newStore(t, "t1")
	dec := agent.Decider{Authority: store.AuthorityPerson, Policy: 3, Login: "alice", Node: "n-phone", NotAfter: 4321}
	run := agent.Run{ID: "r1", ThreadID: "t1", Ordinal: 1, Status: agent.RunQueued, QueuePos: 1, Decider: dec}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Runs: []agent.Run{run}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetRun(ctx, "r1"); err != nil || got.Decider != dec {
		t.Fatalf("the run: %+v, %v", got, err)
	}
	run.Status, run.QueuePos, run.Decider = agent.RunStarting, 0, agent.Decider{}
	if _, err := s.CommitBatch(ctx, "t1", store.Batch{Runs: []agent.Run{run}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetRun(ctx, "r1"); err != nil || got.Status != agent.RunStarting || got.Decider != dec {
		t.Fatalf("the run after an update: %+v, %v", got, err)
	}
}

// The sidebar fields and the last running process are kept as the thread was
// created with them and as every patch sets them; a patch that leaves one
// out leaves it alone.
func TestThreadSidebarFieldsRoundTrip(t *testing.T) {
	s := New()
	mustCreate(t, s, agent.Thread{ID: "t1", Owner: "alice", Machine: "node:n1", MachineName: "desk", Status: agent.ThreadIdle,
		LastRunStatus: agent.RunFailed, LastRunEndedAt: 5})
	if th := mustThread(t, s, "t1"); th.MachineName != "desk" || th.LastRunStatus != agent.RunFailed || th.LastRunEndedAt != 5 {
		t.Fatalf("created: %+v", th)
	}
	th, err := updateThread(s, "t1", store.ThreadPatch{
		MachineName: ptr("laptop"), RunnerProc: ptr("run1.2"), ActiveRunStartedAt: ptr(int64(70)),
		LastRunStatus: ptr(string(agent.RunInterrupted)), LastRunEndedAt: ptr(int64(60)),
		AttentionKind: ptr(agent.AttentionNotSent), AttentionText: ptr("Send it again."),
	})
	if err != nil {
		t.Fatal(err)
	}
	if th.MachineName != "laptop" || th.RunnerProc != "run1.2" || th.ActiveRunStartedAt != 70 ||
		th.LastRunStatus != agent.RunInterrupted || th.LastRunEndedAt != 60 ||
		th.Attention != (agent.Attention{Kind: agent.AttentionNotSent, Text: "Send it again."}) {
		t.Fatalf("patched: %+v", th)
	}
	th, err = updateThread(s, "t1", store.ThreadPatch{Title: ptr("x"), RunnerProc: ptr(""), ActiveRunStartedAt: ptr(int64(0))})
	if err != nil {
		t.Fatal(err)
	}
	if th.MachineName != "laptop" || th.RunnerProc != "" || th.ActiveRunStartedAt != 0 || th.LastRunStatus != agent.RunInterrupted {
		t.Fatalf("partly patched: %+v", th)
	}
}

// Deleting a thread removes what is keyed to it without a foreign key too:
// its attachments and the agent messages it sent or received.
func TestDeleteThreadRemovesAttachmentsAndMessages(t *testing.T) {
	s := newStore(t, "t1", "t2")
	for _, id := range []string{"t1", "t2"} {
		if err := s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: id + "-a"}, ThreadID: id, Owner: "alice"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateAgentMessage(ctx, agent.AgentMessage{ID: id + "-m", RequestKey: id + "-k", FromThread: id, ToThread: "t9"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteThread(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAttachment(ctx, "t1-a"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the attachment is left: %v", err)
	}
	if _, err := s.GetAgentMessage(ctx, "t1-m"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the agent message is left: %v", err)
	}
	if _, err := s.GetAttachment(ctx, "t2-a"); err != nil {
		t.Fatalf("another thread's attachment went: %v", err)
	}
	if _, err := s.GetAgentMessage(ctx, "t2-m"); err != nil {
		t.Fatalf("another thread's agent message went: %v", err)
	}
}
