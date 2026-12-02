// Package memstore is an in-memory store.Store. It backs the thread manager's
// tests and is the reference for the SQLite store: where the comments on
// store.Store leave a choice open, this package makes it, and the SQLite
// implementation should behave the same way.
//
// Every value goes in and comes out as a deep copy, so callers can never
// alias the store's state through a returned struct, slice or json.RawMessage.
package memstore

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

var _ store.Store = (*Store)(nil)

// Store is an in-memory store.Store. A single mutex guards all state; every
// method holds it for its whole duration, which makes each call atomic.
type Store struct {
	mu sync.Mutex

	threads     map[string]agent.Thread
	runs        map[string]agent.Run
	items       map[string]agent.Item
	requests    map[string]agent.Request
	events      []agent.Event // ascending Seq
	seq         int64         // last assigned event Seq, global across threads
	outbox      []outboxRow   // insertion order
	receipts    map[receiptKey]store.Receipt
	audit       []store.AuditEntry // append order
	policy      int64
	claims      map[claimKey]string // machine account -> owner
	attachments map[string]agent.Attachment
	messages    map[string]agent.AgentMessage
	reads       map[string]map[string]int64 // user -> thread -> last read seq
}

// outboxRow carries the reason an entry became undeliverable, which
// store.OutboxEntry has no field for.
type outboxRow struct {
	entry  store.OutboxEntry
	reason string
}

type receiptKey struct{ principal, clientID string }

type claimKey struct{ machine, sshUser string }

// New returns an empty Store with policy version 1.
func New() *Store {
	return &Store{
		threads:     map[string]agent.Thread{},
		runs:        map[string]agent.Run{},
		items:       map[string]agent.Item{},
		requests:    map[string]agent.Request{},
		receipts:    map[receiptKey]store.Receipt{},
		policy:      1,
		claims:      map[claimKey]string{},
		attachments: map[string]agent.Attachment{},
		messages:    map[string]agent.AgentMessage{},
		reads:       map[string]map[string]int64{},
	}
}

// Close implements store.Store. There is nothing to release.
func (s *Store) Close() error { return nil }

func notFound(kind, id string) error {
	return fmt.Errorf("%w: %s %q", store.ErrNotFound, kind, id)
}

// --- Threads ---

// CreateThread implements store.Store. It fails with store.ErrConflict when
// the id exists or when the owner already has a live (non-archived) thread
// with the same name, compared case-insensitively.
func (s *Store) CreateThread(_ context.Context, t agent.Thread) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[t.ID]; ok {
		return fmt.Errorf("%w: thread %q exists", store.ErrConflict, t.ID)
	}
	if err := s.checkName(t); err != nil {
		return err
	}
	s.threads[t.ID] = t
	return nil
}

// checkName enforces the per-owner uniqueness of agent names among threads
// that are not archived. It is also applied to patched threads, so renaming
// or unarchiving cannot create a duplicate either.
func (s *Store) checkName(t agent.Thread) error {
	if t.Name == "" || t.ArchivedAt != 0 {
		return nil
	}
	for _, o := range s.threads {
		if o.ID != t.ID && o.Owner == t.Owner && o.ArchivedAt == 0 && strings.EqualFold(o.Name, t.Name) {
			return fmt.Errorf("%w: %s already has an agent named %q", store.ErrConflict, t.Owner, o.Name)
		}
	}
	return nil
}

// GetThread implements store.Store.
func (s *Store) GetThread(_ context.Context, id string) (agent.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[id]
	if !ok {
		return agent.Thread{}, notFound("thread", id)
	}
	return t, nil
}

// GetThreadByName implements store.Store. Archived threads are ignored.
func (s *Store) GetThreadByName(_ context.Context, owner, name string) (agent.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "" {
		for _, t := range s.threads {
			if t.Owner == owner && t.ArchivedAt == 0 && strings.EqualFold(t.Name, name) {
				return t, nil
			}
		}
	}
	return agent.Thread{}, notFound("agent name", name)
}

// ListThreads implements store.Store. A thread is settled when SettledAt is
// set and archived when ArchivedAt is set. Results are ordered by UpdatedAt
// descending, then ID ascending.
func (s *Store) ListThreads(_ context.Context, f store.ThreadFilter) ([]agent.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []agent.Thread
	for _, t := range s.threads {
		switch {
		case len(f.Owners) > 0 && !slices.Contains(f.Owners, t.Owner),
			f.Machine != "" && t.Machine != f.Machine,
			!f.IncludeArchived && t.ArchivedAt != 0,
			!f.IncludeSettled && t.SettledAt != 0:
			continue
		}
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b agent.Thread) int {
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func set[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

func applyPatch(t agent.Thread, p store.ThreadPatch) agent.Thread {
	set(&t.Name, p.Name)
	set(&t.Title, p.Title)
	set(&t.Model, p.Model)
	set(&t.Effort, p.Effort)
	set(&t.PermMode, p.PermMode)
	set(&t.NativeSessionID, p.NativeSessionID)
	set(&t.NativeOpened, p.NativeOpened)
	if p.Status != nil {
		t.Status = agent.ThreadStatus(*p.Status)
	}
	set(&t.ActiveRunID, p.ActiveRunID)
	set(&t.PendingRequestID, p.PendingRequestID)
	set(&t.LastError, p.LastError)
	set(&t.LastErrorClass, p.LastErrorClass)
	set(&t.LimitResetAt, p.LimitResetAt)
	set(&t.ContextTokens, p.ContextTokens)
	set(&t.ContextWindow, p.ContextWindow)
	set(&t.QueuedCount, p.QueuedCount)
	set(&t.PinnedAt, p.PinnedAt)
	set(&t.SettledAt, p.SettledAt)
	set(&t.ArchivedAt, p.ArchivedAt)
	if p.UpdatedAt != 0 {
		t.UpdatedAt = p.UpdatedAt
	}
	return t
}

// DeleteThread implements store.Store. It removes the thread with its runs,
// items, requests, events, outbox rows, attachments and read marks. Audit
// entries, receipts and agent messages are kept: they are records about
// people and other threads, not parts of this one.
func (s *Store) DeleteThread(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[id]; !ok {
		return notFound("thread", id)
	}
	delete(s.threads, id)
	deleteWhere(s.runs, func(r agent.Run) bool { return r.ThreadID == id })
	deleteWhere(s.items, func(it agent.Item) bool { return it.ThreadID == id })
	deleteWhere(s.requests, func(r agent.Request) bool { return r.ThreadID == id })
	deleteWhere(s.attachments, func(a agent.Attachment) bool { return a.ThreadID == id })
	s.events = slices.DeleteFunc(s.events, func(ev agent.Event) bool { return ev.ThreadID == id })
	s.outbox = slices.DeleteFunc(s.outbox, func(r outboxRow) bool { return r.entry.ThreadID == id })
	for _, m := range s.reads {
		delete(m, id)
	}
	return nil
}

func deleteWhere[V any](m map[string]V, match func(V) bool) {
	for k, v := range m {
		if match(v) {
			delete(m, k)
		}
	}
}

// --- Per-user read state ---

// MarkRead implements store.Store. A read mark never moves backwards, so a
// late request from a stale tab cannot un-read newer events.
func (s *Store) MarkRead(_ context.Context, threadID, user string, seq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[threadID]; !ok {
		return notFound("thread", threadID)
	}
	m := s.reads[user]
	if m == nil {
		m = map[string]int64{}
		s.reads[user] = m
	}
	m[threadID] = max(m[threadID], seq)
	return nil
}

// GetReadSeqs implements store.Store. The map is never nil.
func (s *Store) GetReadSeqs(_ context.Context, user string) (map[string]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int64, len(s.reads[user]))
	for k, v := range s.reads[user] {
		out[k] = v
	}
	return out, nil
}

// --- Atomic commit ---

// adopt fills an empty thread id with threadID and rejects a row that names
// another thread, so a batch can never write outside its own thread.
func adopt(field *string, threadID, kind, id string) error {
	if *field == "" {
		*field = threadID
		return nil
	}
	if *field != threadID {
		return fmt.Errorf("%w: %s %q belongs to thread %q, not %q", store.ErrConflict, kind, id, *field, threadID)
	}
	return nil
}

// moved rejects an upsert of a row that already exists in another thread.
func moved(kind, id, have, want string) error {
	return fmt.Errorf("%w: %s %q exists in thread %q, not %q", store.ErrConflict, kind, id, have, want)
}

// CommitBatch implements store.Store. Every row is validated before anything
// is written, so an error leaves the store exactly as it was. Rows with an
// empty ThreadID are assigned to threadID; rows naming another thread, or
// upserts of ids that exist in another thread, fail with store.ErrConflict.
// Outbox rows with an empty State are stored as store.OutboxPending.
func (s *Store) CommitBatch(_ context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return nil, notFound("thread", threadID)
	}

	items := make([]agent.Item, len(b.Items))
	for i, it := range b.Items {
		it = cloneItem(it)
		if err := adopt(&it.ThreadID, threadID, "item", it.ID); err != nil {
			return nil, err
		}
		if old, ok := s.items[it.ID]; ok && old.ThreadID != threadID {
			return nil, moved("item", it.ID, old.ThreadID, threadID)
		}
		items[i] = it
	}
	requests := make([]agent.Request, len(b.Requests))
	for i, r := range b.Requests {
		r = cloneRequest(r)
		if err := adopt(&r.ThreadID, threadID, "request", r.ID); err != nil {
			return nil, err
		}
		if old, ok := s.requests[r.ID]; ok && old.ThreadID != threadID {
			return nil, moved("request", r.ID, old.ThreadID, threadID)
		}
		requests[i] = r
	}
	runs := make([]agent.Run, len(b.Runs))
	ordinals := map[int]string{} // ordinal -> run id within this batch
	for i, r := range b.Runs {
		r = cloneRun(r)
		if err := adopt(&r.ThreadID, threadID, "run", r.ID); err != nil {
			return nil, err
		}
		if old, ok := s.runs[r.ID]; ok && old.ThreadID != threadID {
			return nil, moved("run", r.ID, old.ThreadID, threadID)
		}
		if other, ok := ordinals[r.Ordinal]; ok && other != r.ID {
			return nil, ordinalConflict(threadID, r.Ordinal)
		}
		if err := s.checkOrdinal(r); err != nil {
			return nil, err
		}
		ordinals[r.Ordinal] = r.ID
		runs[i] = r
	}
	if b.ThreadPatch != nil {
		t = applyPatch(t, *b.ThreadPatch)
		if err := s.checkName(t); err != nil {
			return nil, err
		}
	}
	outbox := make([]outboxRow, len(b.Outbox))
	seen := map[string]bool{}
	for i, e := range b.Outbox {
		e = cloneOutbox(e)
		if err := adopt(&e.ThreadID, threadID, "outbox entry", e.ID); err != nil {
			return nil, err
		}
		// The id is the runner write id; the runner drops ids it has seen,
		// so a reused id would silently never reach the agent.
		if seen[e.ID] || s.findOutbox(e.ID) >= 0 {
			return nil, fmt.Errorf("%w: outbox entry %q exists", store.ErrConflict, e.ID)
		}
		seen[e.ID] = true
		if e.State == "" {
			e.State = store.OutboxPending
		}
		outbox[i] = outboxRow{entry: e}
	}
	events := make([]agent.Event, len(b.Events))
	for i, ev := range b.Events {
		ev = cloneEvent(ev)
		if err := adopt(&ev.ThreadID, threadID, "event", strconv.Itoa(i)); err != nil {
			return nil, err
		}
		events[i] = ev
	}

	// Everything is valid: apply.
	for _, it := range items {
		s.items[it.ID] = it
	}
	for _, r := range requests {
		s.requests[r.ID] = r
	}
	for _, r := range runs {
		s.runs[r.ID] = r
	}
	s.outbox = append(s.outbox, outbox...)
	s.audit = append(s.audit, b.Audit...)
	out := make([]agent.Event, len(events))
	for i, ev := range events {
		out[i] = s.appendEventLocked(ev)
		t.LastSeq = out[i].Seq
	}
	if b.AdvanceRunnerSeq != nil {
		t.RunnerSeq = max(t.RunnerSeq, *b.AdvanceRunnerSeq)
	}
	s.threads[threadID] = t
	return out, nil
}

// Snapshot implements store.Store. It holds the lock once for the whole read,
// so the thread, runs, requests, items and Seq all describe the same moment:
// no batch can land between them. Seq is the thread's LastSeq; the items are
// the newest itemLimit (all when itemLimit <= 0) in (pos, id) order, and
// HistoryCursor is what ListItems would return as next for that page.
func (s *Store) Snapshot(_ context.Context, threadID string, itemLimit int) (store.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return store.Snapshot{}, notFound("thread", threadID)
	}
	items, cursor, err := s.itemsLocked(threadID, itemLimit, "")
	if err != nil {
		return store.Snapshot{}, err
	}
	return store.Snapshot{
		Seq:           t.LastSeq,
		Thread:        t,
		Runs:          s.runsLocked(threadID),
		Items:         items,
		Requests:      s.pendingLocked(threadID),
		HistoryCursor: cursor,
	}, nil
}

// appendEventLocked assigns the next Seq, stores ev, and returns a copy.
// The caller holds s.mu and owns ev (it is stored as is).
func (s *Store) appendEventLocked(ev agent.Event) agent.Event {
	s.seq++
	ev.Seq = s.seq
	s.events = append(s.events, ev)
	return cloneEvent(ev)
}

func ordinalConflict(threadID string, ordinal int) error {
	return fmt.Errorf("%w: thread %q already has run ordinal %d", store.ErrConflict, threadID, ordinal)
}

// checkOrdinal mirrors UNIQUE(thread_id, ordinal) on the runs table.
func (s *Store) checkOrdinal(r agent.Run) error {
	for _, o := range s.runs {
		if o.ThreadID == r.ThreadID && o.Ordinal == r.Ordinal && o.ID != r.ID {
			return ordinalConflict(r.ThreadID, r.Ordinal)
		}
	}
	return nil
}

// --- Runs & queue ---

// GetRun implements store.Store.
func (s *Store) GetRun(_ context.Context, id string) (agent.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok {
		return agent.Run{}, notFound("run", id)
	}
	return cloneRun(r), nil
}

// ListRuns implements store.Store, ordered by Ordinal.
func (s *Store) ListRuns(_ context.Context, threadID string) ([]agent.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runsLocked(threadID), nil
}

// runsLocked returns copies of the thread's runs ordered by Ordinal. The
// caller holds s.mu.
func (s *Store) runsLocked(threadID string) []agent.Run {
	var out []agent.Run
	for _, r := range s.runs {
		if r.ThreadID == threadID {
			out = append(out, cloneRun(r))
		}
	}
	slices.SortFunc(out, func(a, b agent.Run) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	return out
}

// queuedLocked returns the thread's queued runs in queue order: QueuePos,
// then Ordinal as a tie-break for rows written with equal positions.
func (s *Store) queuedLocked(threadID string) []agent.Run {
	var q []agent.Run
	for _, r := range s.runs {
		if r.ThreadID == threadID && r.Status == agent.RunQueued {
			q = append(q, r)
		}
	}
	slices.SortFunc(q, func(a, b agent.Run) int {
		return cmp.Or(cmp.Compare(a.QueuePos, b.QueuePos), cmp.Compare(a.Ordinal, b.Ordinal))
	})
	return q
}

// NextQueuedRun implements store.Store.
func (s *Store) NextQueuedRun(_ context.Context, threadID string) (agent.Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queuedLocked(threadID)
	if len(q) == 0 {
		return agent.Run{}, false, nil
	}
	return cloneRun(q[0]), true, nil
}

// --- Items ---

// itemCursor is the decoded form of a ListItems cursor: the thread it was
// made for and the (pos, id) of the oldest item already returned.
type itemCursor struct {
	Thread string `json:"t"`
	Pos    int64  `json:"p"`
	ID     string `json:"i"`
}

func encodeCursor(threadID string, it agent.Item) string {
	// Marshalling three plain fields cannot fail.
	b, _ := json.Marshal(itemCursor{Thread: threadID, Pos: it.Pos, ID: it.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (itemCursor, error) {
	var c itemCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.Thread == "" || c.ID == "" {
		return itemCursor{}, fmt.Errorf("%w: malformed cursor", store.ErrConflict)
	}
	return c, nil
}

func compareItem(a agent.Item, pos int64, id string) int {
	return cmp.Or(cmp.Compare(a.Pos, pos), cmp.Compare(a.ID, id))
}

// ListItems implements store.Store. A limit of zero or less means no limit.
// A malformed cursor, or one made for another thread, fails with an error
// wrapping store.ErrConflict.
func (s *Store) ListItems(_ context.Context, threadID string, limit int, before string) ([]agent.Item, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[threadID]; !ok {
		return nil, "", notFound("thread", threadID)
	}
	return s.itemsLocked(threadID, limit, before)
}

// itemsLocked is ListItems for a thread that exists. The caller holds s.mu.
func (s *Store) itemsLocked(threadID string, limit int, before string) ([]agent.Item, string, error) {
	var all []agent.Item
	for _, it := range s.items {
		if it.ThreadID == threadID {
			all = append(all, it)
		}
	}
	slices.SortFunc(all, func(a, b agent.Item) int { return compareItem(a, b.Pos, b.ID) })

	end := len(all)
	if before != "" {
		c, err := decodeCursor(before)
		if err != nil {
			return nil, "", err
		}
		if c.Thread != threadID {
			return nil, "", fmt.Errorf("%w: cursor is for another thread", store.ErrConflict)
		}
		// The page ends just before the cursor's (pos, id); the cursor item
		// itself need not still exist.
		end, _ = slices.BinarySearchFunc(all, c, func(it agent.Item, c itemCursor) int {
			return compareItem(it, c.Pos, c.ID)
		})
	}
	start := 0
	if limit > 0 {
		start = max(0, end-limit)
	}
	page := make([]agent.Item, 0, end-start)
	for _, it := range all[start:end] {
		page = append(page, cloneItem(it))
	}
	var next string
	if start > 0 {
		next = encodeCursor(threadID, all[start])
	}
	return page, next, nil
}

// GetItem implements store.Store.
func (s *Store) GetItem(_ context.Context, id string) (agent.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[id]
	if !ok {
		return agent.Item{}, notFound("item", id)
	}
	return cloneItem(it), nil
}

// --- Requests ---

// GetRequest implements store.Store.
func (s *Store) GetRequest(_ context.Context, id string) (agent.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok {
		return agent.Request{}, notFound("request", id)
	}
	return cloneRequest(r), nil
}

// ListPendingRequests implements store.Store, oldest first.
func (s *Store) ListPendingRequests(_ context.Context, threadID string) ([]agent.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingLocked(threadID), nil
}

// pendingLocked returns copies of the thread's pending requests, oldest first
// (CreatedAt, then ID). The caller holds s.mu.
func (s *Store) pendingLocked(threadID string) []agent.Request {
	var out []agent.Request
	for _, r := range s.requests {
		if r.ThreadID == threadID && r.Status == agent.ReqPending {
			out = append(out, cloneRequest(r))
		}
	}
	slices.SortFunc(out, func(a, b agent.Request) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// ResolveRequest implements store.Store. Only a request in agent.ReqPending
// changes; an empty answerJSON stores no answer.
func (s *Store) ResolveRequest(_ context.Context, id, status, answerJSON, answeredBy string, resolvedAt int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok {
		return false, notFound("request", id)
	}
	if r.Status != agent.ReqPending {
		return false, nil
	}
	r.Status = status
	r.Answer = nil
	if answerJSON != "" {
		r.Answer = json.RawMessage(answerJSON)
	}
	r.AnsweredBy = answeredBy
	r.ResolvedAt = resolvedAt
	s.requests[id] = r
	return true, nil
}

// --- Events ---

// AppendEvent implements store.Store. ev.ThreadID must name an existing
// thread; its LastSeq follows the new event.
func (s *Store) AppendEvent(_ context.Context, ev agent.Event) (agent.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[ev.ThreadID]
	if !ok {
		return agent.Event{}, notFound("thread", ev.ThreadID)
	}
	out := s.appendEventLocked(cloneEvent(ev))
	t.LastSeq = out.Seq
	s.threads[t.ID] = t
	return out, nil
}

// ListEventsAfter implements store.Store. A maxCount or maxBytes of zero or
// less is no limit. On overflow it returns no events.
func (s *Store) ListEventsAfter(_ context.Context, threadID string, afterSeq int64, maxCount, maxBytes int) ([]agent.Event, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []agent.Event
	size := 0
	for _, ev := range s.events {
		if ev.Seq <= afterSeq || (threadID != "" && ev.ThreadID != threadID) {
			continue
		}
		out = append(out, ev)
		size += len(ev.Payload)
		if (maxCount > 0 && len(out) > maxCount) || (maxBytes > 0 && size > maxBytes) {
			return nil, true, nil
		}
	}
	for i, ev := range out {
		out[i] = cloneEvent(ev)
	}
	return out, false, nil
}

// PruneEventsBefore implements store.Store: it drops events with At < cutoffMs.
func (s *Store) PruneEventsBefore(_ context.Context, cutoffMs int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.events)
	s.events = slices.DeleteFunc(s.events, func(ev agent.Event) bool { return ev.At < cutoffMs })
	return int64(n - len(s.events)), nil
}

// --- Outbox ---

func (s *Store) findOutbox(id string) int {
	return slices.IndexFunc(s.outbox, func(r outboxRow) bool { return r.entry.ID == id })
}

// PendingOutbox implements store.Store, in insertion order.
func (s *Store) PendingOutbox(_ context.Context, threadID string) ([]store.OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for _, r := range s.outbox {
		if r.entry.ThreadID == threadID && r.entry.State == store.OutboxPending {
			out = append(out, cloneOutbox(r.entry))
		}
	}
	return out, nil
}

// setOutbox changes one row under the lock.
func (s *Store) setOutbox(id string, change func(*outboxRow)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.findOutbox(id)
	if i < 0 {
		return notFound("outbox entry", id)
	}
	change(&s.outbox[i])
	return nil
}

// MarkOutboxSent implements store.Store.
func (s *Store) MarkOutboxSent(_ context.Context, id string, runnerSeq int64) error {
	return s.setOutbox(id, func(r *outboxRow) {
		r.entry.State = store.OutboxSent
		r.entry.SentSeq = runnerSeq
	})
}

// MarkOutboxUndeliverable implements store.Store. The reason is kept and can
// be read with UndeliverableReason.
func (s *Store) MarkOutboxUndeliverable(_ context.Context, id, reason string) error {
	return s.setOutbox(id, func(r *outboxRow) {
		r.entry.State = store.OutboxUndeliverable
		r.reason = reason
	})
}

// MarkOutboxUnknown implements store.Store. It sets a row to
// store.OutboxUnknown: logged by the runner, never confirmed written, and the
// process has ended (12 R1).
func (s *Store) MarkOutboxUnknown(_ context.Context, id string) error {
	return s.setOutbox(id, func(r *outboxRow) { r.entry.State = store.OutboxUnknown })
}

// Outbox returns every outbox row of a thread in insertion order, whatever
// its state. It exists for tests.
func (s *Store) Outbox(threadID string) []store.OutboxEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for _, r := range s.outbox {
		if r.entry.ThreadID == threadID {
			out = append(out, cloneOutbox(r.entry))
		}
	}
	return out
}

// UndeliverableReason returns the reason given to MarkOutboxUndeliverable
// for a row, or "" when there is none. It exists for tests.
func (s *Store) UndeliverableReason(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findOutbox(id); i >= 0 {
		return s.outbox[i].reason
	}
	return ""
}

// --- Receipts ---

// PutReceipt implements store.Store. When a receipt exists the stored one is
// returned with existed=true; if its PayloadHash differs from r's, err wraps
// store.ErrConflict as well.
func (s *Store) PutReceipt(_ context.Context, r store.Receipt) (store.Receipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := receiptKey{r.Principal, r.ClientID}
	if old, ok := s.receipts[k]; ok {
		if old.PayloadHash != r.PayloadHash {
			return cloneReceipt(old), true, fmt.Errorf("%w: client id %q was used for another command", store.ErrConflict, r.ClientID)
		}
		return cloneReceipt(old), true, nil
	}
	s.receipts[k] = cloneReceipt(r)
	return cloneReceipt(r), false, nil
}

// PruneReceiptsBefore implements store.Store: it drops receipts with
// CreatedAt < cutoffMs.
func (s *Store) PruneReceiptsBefore(_ context.Context, cutoffMs int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, r := range s.receipts {
		if r.CreatedAt < cutoffMs {
			delete(s.receipts, k)
			n++
		}
	}
	return n, nil
}

// --- Audit ---

// AppendAudit implements store.Store.
func (s *Store) AppendAudit(_ context.Context, e store.AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audit = append(s.audit, e)
	return nil
}

// ListAudit implements store.Store. Entries come in append order (newest
// last). SinceMs keeps entries with At >= SinceMs. Owner keeps entries whose
// thread currently exists and belongs to Owner; entries without a thread are
// dropped when Owner is set. Limit > 0 keeps the newest Limit entries.
func (s *Store) ListAudit(_ context.Context, f store.AuditFilter) ([]store.AuditEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.AuditEntry
	for _, e := range s.audit {
		if (f.ThreadID != "" && e.ThreadID != f.ThreadID) || e.At < f.SinceMs {
			continue
		}
		if f.Owner != "" {
			if t, ok := s.threads[e.ThreadID]; !ok || t.Owner != f.Owner {
				continue
			}
		}
		out = append(out, e)
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[len(out)-f.Limit:]
	}
	return out, nil
}

// --- Policy and machine accounts ---

// PolicyVersion implements store.Store. It starts at 1.
func (s *Store) PolicyVersion(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policy, nil
}

// BumpPolicyVersion implements store.Store and returns the new version.
func (s *Store) BumpPolicyVersion(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy++
	return s.policy, nil
}

// ClaimMachineAccount implements store.Store. The first owner to ask holds
// the account; asking again as that owner succeeds, anyone else gets the
// holder and claimed=false.
func (s *Store) ClaimMachineAccount(_ context.Context, machine, sshUser, owner string) (string, bool, error) {
	if owner == "" {
		return "", false, errors.New("memstore: claim needs an owner")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := claimKey{machine, sshUser}
	cur, ok := s.claims[k]
	if !ok {
		s.claims[k] = owner
		return owner, true, nil
	}
	return cur, cur == owner, nil
}

// --- Attachments ---

// CreateAttachment implements store.Store. A duplicate id is store.ErrConflict.
func (s *Store) CreateAttachment(_ context.Context, a agent.Attachment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.attachments[a.ID]; ok {
		return fmt.Errorf("%w: attachment %q exists", store.ErrConflict, a.ID)
	}
	s.attachments[a.ID] = a
	return nil
}

// GetAttachment implements store.Store.
func (s *Store) GetAttachment(_ context.Context, id string) (agent.Attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attachments[id]
	if !ok {
		return agent.Attachment{}, notFound("attachment", id)
	}
	return a, nil
}

// MarkAttachmentSent implements store.Store.
func (s *Store) MarkAttachmentSent(_ context.Context, id, remotePath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attachments[id]
	if !ok {
		return notFound("attachment", id)
	}
	a.Sent, a.RemotePath = true, remotePath
	s.attachments[id] = a
	return nil
}

// --- Agent messages ---

// messageByKeyLocked finds the message holding a non-empty request key.
func (s *Store) messageByKeyLocked(key string) (agent.AgentMessage, bool) {
	if key != "" {
		for _, m := range s.messages {
			if m.RequestKey == key {
				return m, true
			}
		}
	}
	return agent.AgentMessage{}, false
}

// CreateAgentMessage implements store.Store. An existing non-empty
// RequestKey returns that row with created=false; a duplicate id is
// store.ErrConflict.
func (s *Store) CreateAgentMessage(_ context.Context, m agent.AgentMessage) (agent.AgentMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.messageByKeyLocked(m.RequestKey); ok {
		return cloneMessage(old), false, nil
	}
	if _, ok := s.messages[m.ID]; ok {
		return agent.AgentMessage{}, false, fmt.Errorf("%w: agent message %q exists", store.ErrConflict, m.ID)
	}
	s.messages[m.ID] = cloneMessage(m)
	return cloneMessage(m), true, nil
}

// GetAgentMessage implements store.Store.
func (s *Store) GetAgentMessage(_ context.Context, id string) (agent.AgentMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.messages[id]
	if !ok {
		return agent.AgentMessage{}, notFound("agent message", id)
	}
	return cloneMessage(m), nil
}

// UpdateAgentMessage implements store.Store by replacing the row with m.ID.
// Taking a request key another message holds is store.ErrConflict.
func (s *Store) UpdateAgentMessage(_ context.Context, m agent.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.messages[m.ID]; !ok {
		return notFound("agent message", m.ID)
	}
	if other, ok := s.messageByKeyLocked(m.RequestKey); ok && other.ID != m.ID {
		return fmt.Errorf("%w: request key %q belongs to message %q", store.ErrConflict, m.RequestKey, other.ID)
	}
	s.messages[m.ID] = cloneMessage(m)
	return nil
}

// ListOpenAgentMessages implements store.Store: messages to toThread that are
// queued or delivered, oldest first (CreatedAt, then ID).
func (s *Store) ListOpenAgentMessages(_ context.Context, toThread string) ([]agent.AgentMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []agent.AgentMessage
	for _, m := range s.messages {
		if m.ToThread == toThread && (m.State == agent.MsgQueued || m.State == agent.MsgDelivered) {
			out = append(out, cloneMessage(m))
		}
	}
	slices.SortFunc(out, func(a, b agent.AgentMessage) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// CountPairMessagesSince implements store.Store, counting both directions.
func (s *Store) CountPairMessagesSince(_ context.Context, threadA, threadB string, sinceMs int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.messages {
		pair := (m.FromThread == threadA && m.ToThread == threadB) || (m.FromThread == threadB && m.ToThread == threadA)
		if pair && m.CreatedAt >= sinceMs {
			n++
		}
	}
	return n, nil
}

// --- Copies ---

func cloneRaw(b json.RawMessage) json.RawMessage { return bytes.Clone(b) }

func cloneItem(it agent.Item) agent.Item {
	it.Payload = cloneRaw(it.Payload)
	return it
}

func cloneRun(r agent.Run) agent.Run {
	r.OutputSchema = cloneRaw(r.OutputSchema)
	r.Output = cloneRaw(r.Output)
	r.Usage = cloneRaw(r.Usage)
	if r.Failure != nil {
		f := *r.Failure
		r.Failure = &f
	}
	return r
}

func cloneRequest(r agent.Request) agent.Request {
	r.Payload = cloneRaw(r.Payload)
	r.Answer = cloneRaw(r.Answer)
	return r
}

func cloneEvent(ev agent.Event) agent.Event {
	ev.Payload = cloneRaw(ev.Payload)
	return ev
}

func cloneOutbox(e store.OutboxEntry) store.OutboxEntry {
	e.Line = bytes.Clone(e.Line)
	e.Redact = slices.Clone(e.Redact)
	return e
}

func cloneReceipt(r store.Receipt) store.Receipt {
	r.ResultJSON = bytes.Clone(r.ResultJSON)
	return r
}

func cloneMessage(m agent.AgentMessage) agent.AgentMessage {
	m.OutputSchema = cloneRaw(m.OutputSchema)
	m.ReplyJSON = cloneRaw(m.ReplyJSON)
	return m
}
