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
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

var _ store.Store = (*Store)(nil)

// Store is an in-memory store.Store. A single mutex guards all state; every
// method holds it for its whole duration, which makes each call atomic.
type Store struct {
	mu sync.Mutex

	timers  []store.ConductorTimer
	timerID int64

	decisions  []store.Decision
	decisionID int64

	scores map[string]int64 // owner \x00 kind \x00 key -> at

	threads  map[string]agent.Thread
	projects map[string]agent.Project
	shares   []agent.Share
	ledgers  map[string]ledger
	runs     map[string]agent.Run
	items    map[string]agent.Item
	requests map[string]agent.Request
	events   []agent.Event       // ascending Seq
	seq      int64               // last assigned event Seq, global across threads
	outbox   []store.OutboxEntry // insertion order
	receipts map[receiptKey]store.Receipt
	audit    []store.AuditEntry // append order
	// deleteAuditedErr, when set, fails DeleteThreadAudited (a test seam).
	deleteAuditedErr error
	policy           int64
	claims           map[claimKey]string // machine account -> owner
	attachments      map[string]agent.Attachment
	media            map[string]agent.MediaFile
	push             map[string]store.PushSubscription // by endpoint
	activity         []store.ConductorActivity         // ascending ID, all owners
	activityID       int64
	briefs           map[string]int64 // owner -> last brief, unix ms
	messages         map[string]agent.AgentMessage
	reads            map[string]map[string]int64 // user -> thread -> last read seq
	// pruned is, per thread, the highest event sequence PruneEventsBefore has
	// removed. A replay from below it may have lost events (12 R2).
	pruned map[string]int64
	// now is the store's clock, unix milliseconds, for Batch.NotAfter; nil
	// uses the system clock (SetNow).
	now func() int64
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
		media:       map[string]agent.MediaFile{},
		messages:    map[string]agent.AgentMessage{},
		reads:       map[string]map[string]int64{},
		pruned:      map[string]int64{},
	}
}

// SetNow sets the store's clock (unix milliseconds), read inside CommitBatch
// for Batch.NotAfter. Nil restores the system clock. Give it the clock the
// thread manager uses.
func (s *Store) SetNow(now func() int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// clockLocked reads the store's clock. The caller holds s.mu.
func (s *Store) clockLocked() int64 {
	if s.now != nil {
		return s.now()
	}
	return time.Now().UnixMilli()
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
	if t.Conductor {
		for _, o := range s.threads {
			if o.Conductor && o.Owner == t.Owner && o.ArchivedAt == 0 {
				return fmt.Errorf("%w: %s already has a Conductor", store.ErrConflict, t.Owner)
			}
		}
	}
	s.threads[t.ID] = t
	return nil
}

type ledger struct {
	body string
	at   int64
}

// GetLedger implements store.Store.
func (s *Store) GetLedger(_ context.Context, owner string) (string, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.ledgers[owner]
	if !ok {
		return "", 0, store.ErrNotFound
	}
	return l.body, l.at, nil
}

// PutLedger implements store.Store.
func (s *Store) PutLedger(_ context.Context, owner, body string, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ledgers == nil {
		s.ledgers = map[string]ledger{}
	}
	s.ledgers[owner] = ledger{body, at}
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
		if o.ID != t.ID && o.Owner == t.Owner && o.ArchivedAt == 0 && o.ProjectID == t.ProjectID && strings.EqualFold(o.Name, t.Name) {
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
	set(&t.Agent, p.Agent)
	set(&t.Account, p.Account)
	if p.Natives != nil {
		t.Natives = agent.NativeList(*p.Natives)
	}
	set(&t.SwitchAgent, p.SwitchAgent)
	set(&t.SwitchAccount, p.SwitchAccount)
	set(&t.SwitchModel, p.SwitchModel)
	set(&t.SwitchEffort, p.SwitchEffort)
	if p.Goal != nil {
		t.Goal = agent.GoalJSON(*p.Goal)
	}
	if p.Background != nil {
		t.Background = agent.BackgroundList(*p.Background)
	}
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
	set(&t.Phase, p.Phase)
	set(&t.Offline, p.Offline)
	set(&t.PendingKind, p.PendingKind)
	set(&t.LastLine, p.LastLine)
	set(&t.RunnerLogID, p.RunnerLogID)
	set(&t.RunnerProc, p.RunnerProc)
	set(&t.MachineName, p.MachineName)
	set(&t.Attention.Kind, p.AttentionKind)
	set(&t.Attention.Text, p.AttentionText)
	set(&t.DeletingAt, p.DeletingAt)
	set(&t.ActiveRunStartedAt, p.ActiveRunStartedAt)
	if p.LastRunStatus != nil {
		t.LastRunStatus = agent.RunStatus(*p.LastRunStatus)
	}
	set(&t.LastRunEndedAt, p.LastRunEndedAt)
	// The attach generation must rise on every attach, also across hub
	// restarts, so the runner can tell the newest writer; a lower value is a
	// stale writer and is ignored.
	if p.AttachGen != nil && *p.AttachGen > t.AttachGen {
		t.AttachGen = *p.AttachGen
	}
	set(&t.PinnedAt, p.PinnedAt)
	set(&t.ProjectID, p.ProjectID)
	set(&t.ProjectSeen, p.ProjectSeen)
	set(&t.ProjectLead, p.ProjectLead)
	set(&t.SwitchFor, p.SwitchFor)
	set(&t.HomeAgent, p.HomeAgent)
	set(&t.HomeAccount, p.HomeAccount)
	set(&t.HomeModel, p.HomeModel)
	set(&t.HomeEffort, p.HomeEffort)
	set(&t.Payer, p.Payer)
	set(&t.AwayNote, p.AwayNote)
	set(&t.Digest, p.Digest)
	set(&t.DigestTo, p.DigestTo)
	set(&t.Notes, p.Notes)
	set(&t.NotesTo, p.NotesTo)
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
	return s.deleteThreadLocked(id)
}

// DeleteThreadAudited implements store.Store: the thread goes and e is
// appended under one lock, or neither (SetDeleteAuditedErr).
func (s *Store) DeleteThreadAudited(_ context.Context, id string, e store.AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[id]; !ok {
		return notFound("thread", id)
	}
	if s.deleteAuditedErr != nil {
		return s.deleteAuditedErr
	}
	if err := s.deleteThreadLocked(id); err != nil {
		return err
	}
	s.audit = append(s.audit, e)
	return nil
}

// SetDeleteAuditedErr makes DeleteThreadAudited fail with err, changing
// nothing (nil: succeed), for tests of a store that fails mid-transaction.
func (s *Store) SetDeleteAuditedErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteAuditedErr = err
}

func (s *Store) deleteThreadLocked(id string) error {
	if _, ok := s.threads[id]; !ok {
		return notFound("thread", id)
	}
	delete(s.threads, id)
	deleteWhere(s.runs, func(r agent.Run) bool { return r.ThreadID == id })
	deleteWhere(s.items, func(it agent.Item) bool { return it.ThreadID == id })
	deleteWhere(s.requests, func(r agent.Request) bool { return r.ThreadID == id })
	deleteWhere(s.attachments, func(a agent.Attachment) bool { return a.ThreadID == id })
	deleteWhere(s.messages, func(m agent.AgentMessage) bool { return m.FromThread == id || m.ToThread == id })
	s.events = slices.DeleteFunc(s.events, func(ev agent.Event) bool { return ev.ThreadID == id })
	s.outbox = slices.DeleteFunc(s.outbox, func(r store.OutboxEntry) bool { return r.ThreadID == id })
	delete(s.pruned, id)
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

// CommitBatch implements store.Store and enforces the rules the contract lists
// for every implementation. Every row and check is validated before anything
// is written, so an error leaves the store exactly as it was. Rows with an
// empty ThreadID are assigned to threadID; rows naming another thread, or
// upserts of ids that exist in another thread, fail with store.ErrConflict.
//
// Requests: an upsert of an existing request (stored, or earlier in the same
// batch) is merged by mergeRequest; a change to what the request asks fails
// with store.ErrConflict.
//
// Checks, all against the store as it was before the batch:
//   - a request in ExpectPending must exist in this thread, be pending and
//     have neither an Answer nor an AnsweredBy recorded;
//   - with ExpectProc set, its stored Proc must equal ExpectProc (an empty
//     stored Proc never does);
//   - a non-zero ExpectPolicy must equal the current policy version;
//   - a Receipt whose (principal, client id) is already stored fails.
//
// Each of these fails with store.ErrConflict. Last, a non-zero NotAfter
// earlier than the store's clock (SetNow) fails the batch with
// store.ErrExpired; equal is allowed. The clock is read with the checks and
// once more just before the batch is applied.
//
// Outbox: new rows are stored in state pending (an empty State means
// pending; any other initial state fails with store.ErrConflict). An
// OutboxStates id must name a row of this thread, stored or added by this
// batch (store.ErrNotFound when there is none, store.ErrConflict when it
// belongs to another thread). States apply after the batch's new rows and in
// order, each one checked by outboxMove against the row as the earlier ones
// left it. The Reason of an undeliverable or unknown state is stored on the
// row; a row that becomes sent has none.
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
	if err := s.checkExpectations(threadID, b); err != nil {
		return nil, err
	}
	// requests holds the merged value of every request the batch touches, in
	// the order they first appear.
	requests := map[string]agent.Request{}
	var reqOrder []string
	for _, r := range b.Requests {
		r = cloneRequest(r)
		if err := adopt(&r.ThreadID, threadID, "request", r.ID); err != nil {
			return nil, err
		}
		old, ok := requests[r.ID]
		if !ok {
			old, ok = s.requests[r.ID]
			reqOrder = append(reqOrder, r.ID)
		}
		if ok {
			if old.ThreadID != threadID {
				return nil, moved("request", r.ID, old.ThreadID, threadID)
			}
			merged, err := mergeRequest(old, r)
			if err != nil {
				return nil, err
			}
			r = merged
		}
		requests[r.ID] = r
	}
	runs := make([]agent.Run, len(b.Runs))
	ordinals := map[int]string{} // ordinal -> run id within this batch
	for i, r := range b.Runs {
		r = cloneRun(r)
		if err := adopt(&r.ThreadID, threadID, "run", r.ID); err != nil {
			return nil, err
		}
		if old, ok := s.runs[r.ID]; ok {
			if old.ThreadID != threadID {
				return nil, moved("run", r.ID, old.ThreadID, threadID)
			}
			// The decider is written with the run and never changed.
			r.Decider = old.Decider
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
	outbox := make([]store.OutboxEntry, len(b.Outbox))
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
		switch e.State {
		case "":
			e.State = store.OutboxPending
		case store.OutboxPending:
		default:
			return nil, fmt.Errorf("%w: outbox entry %q is inserted as %q; rows start pending", store.ErrConflict, e.ID, e.State)
		}
		outbox[i] = e
	}
	events := make([]agent.Event, len(b.Events))
	for i, ev := range b.Events {
		ev = cloneEvent(ev)
		if err := adopt(&ev.ThreadID, threadID, "event", strconv.Itoa(i)); err != nil {
			return nil, err
		}
		events[i] = ev
	}
	var receipt *store.Receipt
	if b.Receipt != nil {
		rc := cloneReceipt(*b.Receipt)
		if _, ok := s.receipts[receiptKey{rc.Principal, rc.ClientID}]; ok {
			return nil, fmt.Errorf("%w: client id %q already has a receipt", store.ErrConflict, rc.ClientID)
		}
		receipt = &rc
	}
	// changed holds the rows OutboxStates change, as they will be stored,
	// keyed by id; a row added by this batch is changed in outbox directly.
	changed := map[string]store.OutboxEntry{}
	for _, st := range b.OutboxStates {
		row, ok := changed[st.ID]
		var added *store.OutboxEntry
		if !ok {
			if j := s.findOutbox(st.ID); j >= 0 {
				row = s.outbox[j]
			} else if j := slices.IndexFunc(outbox, func(r store.OutboxEntry) bool { return r.ID == st.ID }); j >= 0 {
				added = &outbox[j]
				row = *added
			} else {
				return nil, notFound("outbox entry", st.ID)
			}
		}
		if row.ThreadID != threadID {
			return nil, moved("outbox entry", st.ID, row.ThreadID, threadID)
		}
		row, err := outboxMove(row, st)
		if err != nil {
			return nil, err
		}
		if added != nil {
			*added = row
		} else {
			changed[st.ID] = row
		}
	}

	// The attachment claims (store.Batch.Attachments), checked against the
	// store as it is before the batch.
	claimed := make([]agent.Attachment, 0, len(b.Attachments))
	for _, c := range b.Attachments {
		a, ok := s.attachments[c.ID]
		if c.ID == "" || c.MessageID == "" || c.Owner == "" || !ok || a.ThreadID != threadID || a.Owner != c.Owner ||
			(a.MessageID != "" && (a.ClientID == "" || a.ClientID != c.ClientID)) {
			return nil, fmt.Errorf("%w: attachment %q cannot be claimed", store.ErrConflict, c.ID)
		}
		a.MessageID, a.ClientID, a.RemotePath, a.Sent = c.MessageID, c.ClientID, c.RemotePath, true
		claimed = append(claimed, a)
	}

	// The deadline again, after every check of the batch and immediately
	// before it is applied, as the SQLite store does before its commit: the
	// last point at which the batch can still be refused whole. The apply
	// below is memory writes under s.mu, with no clock read between.
	if b.NotAfter != 0 {
		if now := s.clockLocked(); now > b.NotAfter {
			return nil, fmt.Errorf("%w: now %d is after %d at the commit", store.ErrExpired, now, b.NotAfter)
		}
	}

	// Everything is valid: apply.
	for _, a := range claimed {
		s.attachments[a.ID] = a
	}
	for _, it := range items {
		s.items[it.ID] = it
	}
	for _, id := range reqOrder {
		s.requests[id] = requests[id]
	}
	for _, r := range runs {
		s.runs[r.ID] = r
	}
	for id, row := range changed {
		s.outbox[s.findOutbox(id)] = row
	}
	s.outbox = append(s.outbox, outbox...)
	if receipt != nil {
		s.receipts[receiptKey{receipt.Principal, receipt.ClientID}] = *receipt
	}
	s.audit = append(s.audit, b.Audit...)
	for _, sc := range b.Scores {
		s.addScoreLocked(sc.Owner, sc.Kind, sc.Key, sc.At)
	}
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

// checkExpectations applies a batch's ExpectPending, ExpectProc and
// ExpectPolicy to the store as it is before the batch. The caller holds s.mu.
func (s *Store) checkExpectations(threadID string, b store.Batch) error {
	if b.ExpectPolicy != 0 && b.ExpectPolicy != s.policy {
		return fmt.Errorf("%w: authorised under policy version %d, current is %d", store.ErrConflict, b.ExpectPolicy, s.policy)
	}
	for _, id := range b.ExpectPending {
		r, ok := s.requests[id]
		if !ok || r.ThreadID != threadID || r.Status != agent.ReqPending || len(r.Answer) > 0 || r.AnsweredBy != "" {
			return fmt.Errorf("%w: request %q is no longer undecided", store.ErrConflict, id)
		}
		if b.ExpectProc != "" && r.Proc != b.ExpectProc {
			return fmt.Errorf("%w: request %q belongs to agent process %q, not %q", store.ErrConflict, id, r.Proc, b.ExpectProc)
		}
	}
	if b.NotAfter != 0 {
		if now := s.clockLocked(); now > b.NotAfter {
			return fmt.Errorf("%w: now %d is after %d", store.ErrExpired, now, b.NotAfter)
		}
	}
	return nil
}

// mergeRequest applies an upsert r to the stored request old, as the
// contract's rules say. What the request asks (Kind, NativeID, Proc,
// ThreadID, RunID, ItemID, Payload, compared byte for byte, and CreatedAt)
// never changes: a difference fails with store.ErrConflict. The status moves
// only forward, from pending to any other status; an upsert that would reopen
// a request or turn one final status into another keeps the stored status and
// its ResolvedAt. An Answer or AnsweredBy is taken only while the stored one
// is empty; a stored one is never cleared or replaced.
func mergeRequest(old, r agent.Request) (agent.Request, error) {
	switch {
	case old.Kind != r.Kind, old.NativeID != r.NativeID, old.Proc != r.Proc, old.ThreadID != r.ThreadID,
		old.RunID != r.RunID, old.ItemID != r.ItemID, !bytes.Equal(old.Payload, r.Payload), old.CreatedAt != r.CreatedAt:
		return agent.Request{}, fmt.Errorf("%w: request %q exists and what it asks cannot change", store.ErrConflict, r.ID)
	}
	out := old
	if old.Status == agent.ReqPending {
		out.Status, out.ResolvedAt = r.Status, r.ResolvedAt
	}
	if len(out.Answer) == 0 {
		out.Answer = r.Answer
	}
	if out.AnsweredBy == "" {
		out.AnsweredBy = r.AnsweredBy
	}
	return out, nil
}

// outboxMove returns row after the state change st, or an error when the
// contract does not allow it: pending -> sent | undeliverable | unknown,
// unknown -> sent and undeliverable -> sent; sent is final, and a change to
// sent must carry the runner sequence of the logged line (SentSeq > 0).
// Every refusal wraps store.ErrConflict.
func outboxMove(row store.OutboxEntry, st store.OutboxState) (store.OutboxEntry, error) {
	allowed := false
	switch st.State {
	case store.OutboxSent:
		allowed = row.State == store.OutboxPending || row.State == store.OutboxUnknown || row.State == store.OutboxUndeliverable
		if allowed && st.SentSeq <= 0 {
			return row, fmt.Errorf("%w: outbox entry %q marked sent without the runner sequence of its line", store.ErrConflict, row.ID)
		}
	case store.OutboxUndeliverable, store.OutboxUnknown:
		allowed = row.State == store.OutboxPending
	}
	if !allowed {
		return row, fmt.Errorf("%w: outbox entry %q cannot go from %q to %q", store.ErrConflict, row.ID, row.State, st.State)
	}
	row.State = st.State
	switch st.State {
	case store.OutboxSent:
		row.SentSeq, row.Reason = st.SentSeq, ""
	default:
		row.Reason = st.Reason
	}
	return row, nil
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

func (s *Store) RunStartedAfter(_ context.Context, threadID string, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.ThreadID == threadID && r.StartedAt > at {
			return true, nil
		}
	}
	return false, nil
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
// less is no limit. A cursor below the highest sequence pruned for the thread
// (for threadID "", for any thread) is ReplayPruned; on ReplayPruned and
// ReplayOverflow no events are returned.
func (s *Store) ListEventsAfter(_ context.Context, threadID string, afterSeq int64, maxCount, maxBytes int) ([]agent.Event, store.ReplayOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mark := s.prunedThroughLocked(threadID); mark > 0 && afterSeq < mark {
		return nil, store.ReplayPruned, nil
	}
	var out []agent.Event
	size := 0
	for _, ev := range s.events {
		if ev.Seq <= afterSeq || (threadID != "" && ev.ThreadID != threadID) {
			continue
		}
		out = append(out, ev)
		size += len(ev.Payload)
		if (maxCount > 0 && len(out) > maxCount) || (maxBytes > 0 && size > maxBytes) {
			return nil, store.ReplayOverflow, nil
		}
	}
	for i, ev := range out {
		out[i] = cloneEvent(ev)
	}
	return out, store.ReplayOK, nil
}

// prunedThroughLocked returns the highest pruned sequence of a thread, or of
// all threads for "". The caller holds s.mu.
func (s *Store) prunedThroughLocked(threadID string) int64 {
	if threadID != "" {
		return s.pruned[threadID]
	}
	var mark int64
	for _, m := range s.pruned {
		mark = max(mark, m)
	}
	return mark
}

// PruneEventsBefore implements store.Store: it drops events with At <
// cutoffMs and raises each affected thread's pruned mark to the highest
// sequence it dropped.
func (s *Store) PruneEventsBefore(_ context.Context, cutoffMs int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.events)
	s.events = slices.DeleteFunc(s.events, func(ev agent.Event) bool {
		if ev.At >= cutoffMs {
			return false
		}
		s.pruned[ev.ThreadID] = max(s.pruned[ev.ThreadID], ev.Seq)
		return true
	})
	return int64(n - len(s.events)), nil
}

// --- Outbox ---

func (s *Store) findOutbox(id string) int {
	return slices.IndexFunc(s.outbox, func(r store.OutboxEntry) bool { return r.ID == id })
}

// PendingOutbox implements store.Store, in insertion order.
func (s *Store) PendingOutbox(_ context.Context, threadID string) ([]store.OutboxEntry, error) {
	return s.outboxByState(threadID, store.OutboxPending)
}

func (s *Store) UnknownOutbox(_ context.Context, threadID string) ([]store.OutboxEntry, error) {
	return s.outboxByState(threadID, store.OutboxUnknown)
}

func (s *Store) outboxByState(threadID, state string) ([]store.OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for _, r := range s.outbox {
		if r.ThreadID == threadID && r.State == state {
			out = append(out, cloneOutbox(r))
		}
	}
	return out, nil
}

// ListOutbox implements store.Store: every row of the thread in insertion
// order, whatever its state.
func (s *Store) ListOutbox(_ context.Context, threadID string) ([]store.OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for _, r := range s.outbox {
		if r.ThreadID == threadID {
			out = append(out, cloneOutbox(r))
		}
	}
	return out, nil
}

// --- Receipts ---

// GetReceipt implements store.Store.
func (s *Store) GetReceipt(_ context.Context, principal, clientID string) (store.Receipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.receipts[receiptKey{principal, clientID}]
	if !ok {
		return store.Receipt{}, false, nil
	}
	return cloneReceipt(r), true, nil
}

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
// ReleaseMachineAccounts implements store.Store.
func (s *Store) ReleaseMachineAccounts(_ context.Context, machine, owner string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, o := range s.claims {
		if k.machine == machine && o == owner {
			delete(s.claims, k)
			n++
		}
	}
	return n, nil
}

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

// MachineAccountOwner implements store.Store without mutating claims.
func (s *Store) MachineAccountOwner(_ context.Context, machine, sshUser string) (string, bool, error) {
	if machine == "" || sshUser == "" {
		return "", false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.claims[claimKey{machine, sshUser}]
	return cur, ok, nil
}

// --- Attachments ---

// CreateAttachment implements store.Store. A duplicate id is store.ErrConflict.
// CreateMedia implements store.Store.
func (s *Store) CreateMedia(_ context.Context, m agent.MediaFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[m.ThreadID]; !ok {
		return notFound("thread", m.ThreadID)
	}
	if _, ok := s.media[m.ID]; !ok {
		s.media[m.ID] = m
	}
	return nil
}

// GetMedia implements store.Store.
func (s *Store) GetMedia(_ context.Context, id string) (agent.MediaFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.media[id]
	if !ok {
		return m, notFound("media", id)
	}
	if _, ok := s.threads[m.ThreadID]; !ok {
		delete(s.media, id) // went with its thread
		return agent.MediaFile{}, notFound("media", id)
	}
	m.Kind = agent.MediaKind(m.Mime)
	return m, nil
}

// ListMediaPaths implements store.Store.
func (s *Store) ListMediaPaths(_ context.Context) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for id, m := range s.media {
		if _, ok := s.threads[m.ThreadID]; ok {
			out[m.Path] = true
		} else {
			delete(s.media, id)
		}
	}
	return out, nil
}

// PutPushSubscription implements store.Store.
func (s *Store) PutPushSubscription(_ context.Context, p store.PushSubscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.push == nil {
		s.push = map[string]store.PushSubscription{}
	}
	if old, ok := s.push[p.Endpoint]; ok && old.Login == p.Login {
		p.CreatedAt = old.CreatedAt
	}
	s.push[p.Endpoint] = p
	return nil
}

// ListPushSubscriptions implements store.Store.
func (s *Store) ListPushSubscriptions(_ context.Context, login string) ([]store.PushSubscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.PushSubscription
	for _, p := range s.push {
		if p.Login == login {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b store.PushSubscription) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), strings.Compare(a.Endpoint, b.Endpoint))
	})
	return out, nil
}

// DeletePushSubscription implements store.Store.
func (s *Store) DeletePushSubscription(_ context.Context, login, endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.push[endpoint]; ok && p.Login == login {
		delete(s.push, endpoint)
	}
	return nil
}

// AddConductorActivity implements store.Store.
func (s *Store) AddConductorActivity(_ context.Context, a store.ConductorActivity) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activityID++
	a.ID = s.activityID
	s.activity = append(s.activity, a)
	n := 0
	for i := len(s.activity) - 1; i >= 0; i-- {
		if s.activity[i].Owner == a.Owner {
			n++
			if n > store.ConductorActivityKeep {
				s.activity = slices.Delete(s.activity, i, i+1)
			}
		}
	}
	return a.ID, nil
}

// ListConductorActivity implements store.Store.
func (s *Store) ListConductorActivity(_ context.Context, f store.ActivityFilter) ([]store.ConductorActivity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := f.Limit
	if limit <= 0 || limit > store.ConductorActivityKeep*4 {
		limit = store.ConductorActivityKeep
	}
	var out []store.ConductorActivity
	for i := len(s.activity) - 1; i >= 0 && len(out) < limit; i-- {
		a := s.activity[i]
		if a.Owner != f.Owner || (f.Before > 0 && a.ID >= f.Before) || a.At <= f.SinceAt {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// GetBriefAt implements store.Store.
func (s *Store) GetBriefAt(_ context.Context, owner string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.briefs[owner], nil
}

// PutBriefAt implements store.Store.
func (s *Store) PutBriefAt(_ context.Context, owner string, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.briefs == nil {
		s.briefs = map[string]int64{}
	}
	s.briefs[owner] = at
	return nil
}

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

// ListAttachments implements store.Store.
func (s *Store) ListAttachments(_ context.Context, f store.AttachmentFilter) ([]agent.Attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []agent.Attachment
	for _, a := range s.attachments {
		if f.ThreadID != "" && a.ThreadID != f.ThreadID {
			continue
		}
		if f.UnclaimedBefore != 0 && (a.MessageID != "" || a.CreatedAt >= f.UnclaimedBefore) {
			continue
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(x, y agent.Attachment) int {
		if c := cmp.Compare(x.CreatedAt, y.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	return out, nil
}

// DeleteAttachment implements store.Store.
func (s *Store) DeleteAttachment(_ context.Context, id string, unclaimedOnly bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attachments[id]
	if !ok {
		return notFound("attachment", id)
	}
	if unclaimedOnly && a.MessageID != "" {
		return fmt.Errorf("%w: attachment %q is referred to by a message", store.ErrConflict, id)
	}
	delete(s.attachments, id)
	return nil
}

// AttachmentBytes implements store.Store.
func (s *Store) AttachmentBytes(_ context.Context, threadID string) (thread, total int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.attachments {
		total += a.Size
		if a.ThreadID == threadID {
			thread += a.Size
		}
	}
	return thread, total, nil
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

// AddConductorTimer implements store.Store.
func (s *Store) AddConductorTimer(_ context.Context, t store.ConductorTimer) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timerID++
	t.ID = s.timerID
	s.timers = append(s.timers, t)
	return t.ID, nil
}

func (s *Store) timersWhere(keep func(store.ConductorTimer) bool) []store.ConductorTimer {
	var out []store.ConductorTimer
	for _, t := range s.timers {
		if t.DeliveredAt == 0 && keep(t) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b store.ConductorTimer) int {
		if a.At != b.At {
			return cmp.Compare(a.At, b.At)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// ListConductorTimers implements store.Store.
func (s *Store) ListConductorTimers(_ context.Context, owner string) ([]store.ConductorTimer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timersWhere(func(t store.ConductorTimer) bool { return t.Owner == owner }), nil
}

// DueConductorTimers implements store.Store.
func (s *Store) DueConductorTimers(_ context.Context, now, staleBefore int64) ([]store.ConductorTimer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timersWhere(func(t store.ConductorTimer) bool { return t.At <= now && t.FiredAt < staleBefore }), nil
}

// ClaimConductorTimer implements store.Store.
func (s *Store) ClaimConductorTimer(_ context.Context, id, at, staleBefore int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.timers {
		if t.ID == id && t.DeliveredAt == 0 && t.FiredAt < staleBefore {
			s.timers[i].FiredAt = at
			return true, nil
		}
	}
	return false, nil
}

// DeliveredConductorTimer implements store.Store.
func (s *Store) DeliveredConductorTimer(_ context.Context, id, claimedAt, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.timers {
		if t.ID == id && t.FiredAt == claimedAt && t.DeliveredAt == 0 {
			s.timers[i].DeliveredAt = at
			return true, nil
		}
	}
	return false, nil
}

// CancelConductorTimer implements store.Store.
func (s *Store) CancelConductorTimer(_ context.Context, owner string, id int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.timers {
		if t.ID == id && t.Owner == owner && t.DeliveredAt == 0 {
			s.timers = slices.Delete(s.timers, i, i+1)
			return true, nil
		}
	}
	return false, nil
}

// AddDecision implements store.Store.
func (s *Store) AddDecision(_ context.Context, d store.Decision) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisionID++
	d.ID = s.decisionID
	d.Options = append([]string(nil), d.Options...)
	s.decisions = append(s.decisions, d)
	return d.ID, nil
}

// ListOpenDecisions implements store.Store.
func (s *Store) ListOpenDecisions(_ context.Context, owner string) ([]store.Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Decision
	for i := len(s.decisions) - 1; i >= 0; i-- {
		if d := s.decisions[i]; d.Owner == owner && d.ClosedAt == 0 && d.PendingAt == 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

// ListAnsweredDecisions implements store.Store.
func (s *Store) ListAnsweredDecisions(_ context.Context, owner string, since int64) ([]store.Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Decision
	for _, d := range s.decisions {
		if d.Owner == owner && d.ClosedAt != 0 && d.ClosedAt >= since && d.Answer != "" {
			out = append(out, d)
		}
	}
	slices.SortStableFunc(out, func(a, b store.Decision) int { return cmp.Compare(b.ClosedAt, a.ClosedAt) })
	if len(out) > 50 {
		out = out[:50]
	}
	return out, nil
}

// GetDecision implements store.Store.
func (s *Store) GetDecision(_ context.Context, id int64) (store.Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.decisions {
		if d.ID == id {
			return d, nil
		}
	}
	return store.Decision{}, store.ErrNotFound
}

// CloseDecision implements store.Store.
func (s *Store) CloseDecision(_ context.Context, owner string, id int64, answer string, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.ClosedAt == 0 && d.PendingAt == 0 {
			s.decisions[i].ClosedAt, s.decisions[i].Answer = at, answer
			return true, nil
		}
	}
	return false, nil
}

// ReserveDecision implements store.Store.
func (s *Store) ReserveDecision(_ context.Context, owner string, id int64, answer, chosen string, chosenUntil int64, dest, caller, attempt string, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.ClosedAt == 0 && d.PendingAt == 0 {
			s.decisions[i].PendingAt, s.decisions[i].Answer, s.decisions[i].PendingDest, s.decisions[i].PendingCaller = at, answer, dest, caller
			s.decisions[i].PendingAttempt, s.decisions[i].Chosen = attempt, chosen
			s.decisions[i].GrantUsedAt, s.decisions[i].GrantAttempt, s.decisions[i].GrantSentAt, s.decisions[i].ChosenAt = 0, "", 0, 0
			s.decisions[i].GrantText, s.decisions[i].ChosenUntil = "", chosenUntil
			if chosen != "" {
				s.decisions[i].ChosenAt = at
			}
			return true, nil
		}
	}
	return false, nil
}

// SettleDecision implements store.Store.
func (s *Store) SettleDecision(_ context.Context, owner string, id int64, attempt string, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.ClosedAt == 0 && d.PendingAt != 0 && d.PendingAttempt == attempt {
			s.decisions[i].ClosedAt, s.decisions[i].PendingAt = at, 0
			if d.ChosenUntil <= at { // as MayApprove: valid while SessionExpiresAt > now
				s.decisions[i].Chosen = ""
			}
		}
	}
	return nil
}

// ReleaseDecision implements store.Store.
func (s *Store) ReleaseDecision(_ context.Context, owner string, id int64, attempt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.ClosedAt == 0 && d.PendingAt != 0 && d.PendingAttempt == attempt {
			s.decisions[i].PendingAt, s.decisions[i].Answer, s.decisions[i].PendingDest, s.decisions[i].PendingCaller = 0, "", "", ""
			s.decisions[i].PendingAttempt, s.decisions[i].Chosen, s.decisions[i].ChosenAt = "", "", 0
		}
	}
	return nil
}

// ClaimDecisionGrant implements store.Store.
func (s *Store) ClaimDecisionGrant(_ context.Context, owner string, id int64, chatID, attempt, text string, notBefore, at int64) (store.Decision, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if chatID == "" || attempt == "" {
		return store.Decision{}, false, nil
	}
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.ClosedAt != 0 && d.PendingAt == 0 && d.Chosen != "" && d.ChosenAt >= notBefore && d.ChatID == chatID && d.GrantSentAt == 0 {
			if d.GrantUsedAt == 0 {
				s.decisions[i].GrantUsedAt, s.decisions[i].GrantAttempt, s.decisions[i].GrantText = at, attempt, text
			}
			return s.decisions[i], true, nil
		}
	}
	return store.Decision{}, false, nil
}

// SettleDecisionGrant implements store.Store.
func (s *Store) SettleDecisionGrant(_ context.Context, owner string, id int64, attempt string, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.decisions {
		if d.ID == id && d.Owner == owner && d.GrantUsedAt != 0 && d.GrantSentAt == 0 && d.GrantAttempt == attempt {
			s.decisions[i].GrantSentAt = at
		}
	}
	return nil
}

// ListPendingDecisions implements store.Store.
func (s *Store) ListPendingDecisions(_ context.Context, before int64) ([]store.Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Decision
	for _, d := range s.decisions {
		if d.ClosedAt == 0 && d.PendingAt != 0 && d.PendingAt < before {
			out = append(out, d)
		}
	}
	return out, nil
}

// AddScore implements store.Store.
func (s *Store) AddScore(_ context.Context, owner, kind, key string, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addScoreLocked(owner, kind, key, at), nil
}

func (s *Store) addScoreLocked(owner, kind, key string, at int64) bool {
	if s.scores == nil {
		s.scores = map[string]int64{}
	}
	k := owner + "\x00" + kind + "\x00" + key
	if _, ok := s.scores[k]; ok {
		return false
	}
	s.scores[k] = at
	return true
}

// CountScores implements store.Store.
func (s *Store) CountScores(_ context.Context, owner string, from, to int64) (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for k, at := range s.scores {
		parts := strings.SplitN(k, "\x00", 3)
		if len(parts) == 3 && parts[0] == owner && at >= from && at < to {
			out[parts[1]]++
		}
	}
	return out, nil
}

// RecordCorrection implements store.Store.
func (s *Store) RecordCorrection(_ context.Context, owner, source string, repeat bool, body string, at int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.addScoreLocked(owner, "correction", source, at) {
		return false, nil
	}
	if repeat {
		s.addScoreLocked(owner, "repeat", source, at)
	}
	if body != "" {
		if s.ledgers == nil {
			s.ledgers = map[string]ledger{}
		}
		s.ledgers[owner] = ledger{body, at}
	}
	return true, nil
}
