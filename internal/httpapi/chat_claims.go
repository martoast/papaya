package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The account claim (docs/chat/12-review-resolutions.md T3), what this
// version can and cannot make atomic. A claim is released when the owner's
// last thread on the machine is deleted (ReleaseThread).
//
// store.Store has no call that creates a thread and claims its account in
// one transaction, and none that releases a claim. So the claim is taken
// last, after every check that can refuse, and immediately before the
// thread is created; and a journal records each claim between the moment it
// is about to be taken and the moment its thread exists. A creation that
// fails after its claim is reported at once (log and audit); a crash in that
// window leaves the journal entry, and CheckClaims, run when the chat opens,
// finds the claim with no thread and reports it. Releasing it needs the
// store call that does not exist yet (stated in the progress note).

// TerminalLister lists the open terminal tabs: who owns each, on which host,
// as which account.
type TerminalLister interface {
	TerminalAccounts() []TerminalAccount
}

// TerminalAccount is one open terminal tab's owner, host and SSH account.
type TerminalAccount struct {
	Owner, Host, User string
}

// terminals lists the open terminal tabs, from ChatOptions.Terminals or the
// Server's hub.
func (s *Server) terminals() []TerminalAccount {
	if s.chat != nil && s.chat.opts.Terminals != nil {
		return s.chat.opts.Terminals.TerminalAccounts()
	}
	if s.hub == nil {
		return nil
	}
	var out []TerminalAccount
	for _, sess := range s.hub.ListOwners(func(string) bool { return true }) {
		out = append(out, TerminalAccount{Owner: sess.Owner, Host: sess.Host, User: sess.User})
	}
	return out
}

// errSharedAccount is the refusal of chat on an account that terminal tabs of
// another person already use.
const errSharedAccount = "this account on %s is already used by another person's terminal tabs, so it is shared; chat is refused there until it belongs to one person (use another account)"

// sharedAccount reports why chat for owner on machine canon (verified
// identity key target) as account acct (effective identity uid) must be
// refused because terminal tabs of someone
// else use the same account there; "" when none do. A tab whose account
// cannot be compared (its identity cannot be resolved) counts as the same:
// unknown is refused.
func (s *Server) sharedAccount(ctx context.Context, owner, canon, target, acct, uid string) string {
	for _, t := range s.terminals() {
		if t.Owner == owner {
			continue
		}
		tc, ok := s.recordedTarget(t.Host)
		if !ok {
			// The tab's machine was never identified: identify it now; one
			// that cannot be identified may be this machine.
			if _, ok := s.identityOf(ctx, s.preciseHost(t.Host)); !ok {
				return fmt.Sprintf(errSharedAccount, canon)
			}
			tc, _ = s.recordedTarget(t.Host)
		}
		if tc != canon {
			continue
		}
		user := t.User
		if user == "" {
			user = s.sshUserFor(t.Host)
		}
		if user == acct {
			return fmt.Sprintf(errSharedAccount, canon)
		}
		other, _, _, err := s.resolveAccount(ctx, target, user, agent.KindClaude, false)
		if err != nil || other == uid {
			return fmt.Sprintf(errSharedAccount, canon)
		}
	}
	return ""
}

// pendingClaim is a claim about to be taken, or taken, whose thread does not
// exist yet.
type pendingClaim struct {
	Machine string `json:"machine"` // the thread's execution target (a verified identity key)
	Key     string `json:"key"`     // the claim's machine key (claimKey)
	Account string `json:"account"` // the effective identity
	Owner   string `json:"owner"`
	At      int64  `json:"at"`
}

// claimJournal is the list of pending claims, kept in a file when the chat
// has a state directory.
type claimJournal struct {
	mu      sync.Mutex
	path    string
	entries []pendingClaim
	loaded  bool
}

func claimJournalPath(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "claims-pending.json")
}

func (j *claimJournal) loadLocked() error {
	if j.loaded || j.path == "" {
		j.loaded = true
		return nil
	}
	raw, err := os.ReadFile(j.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(raw, &j.entries); err != nil {
			return fmt.Errorf("claim journal: %w", err)
		}
	}
	j.loaded = true
	return nil
}

func (j *claimJournal) saveLocked() error {
	if j.path == "" {
		return nil
	}
	raw, err := json.Marshal(j.entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return err
	}
	tmp := j.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, j.path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// begin records p before its claim is taken. A claim that cannot be recorded
// is not taken.
func (j *claimJournal) begin(p pendingClaim) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.loadLocked(); err != nil {
		return err
	}
	j.entries = append(j.entries, p)
	if err := j.saveLocked(); err != nil {
		j.entries = j.entries[:len(j.entries)-1]
		return err
	}
	return nil
}

// end forgets p.
func (j *claimJournal) end(p pendingClaim) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if i := slices.Index(j.entries, p); i >= 0 {
		j.entries = slices.Delete(j.entries, i, i+1)
		if err := j.saveLocked(); err != nil {
			log.Printf("chat: claim journal: %v", err)
		}
	}
}

// list returns a copy of every pending claim, leaving them in the journal.
func (j *claimJournal) list() ([]pendingClaim, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.loadLocked(); err != nil {
		return nil, err
	}
	return slices.Clone(j.entries), nil
}

// StrandedClaim is an account claim with no thread behind it.
type StrandedClaim struct {
	Machine, Key, Account, Owner string
}

// CheckClaims is the compensating check: every claim the journal holds
// whose owner has no thread on that machine is reported (logged and
// audited) and returned. An entry leaves the journal only once it has been
// reconciled (its thread found, or the claim reported); if reading the
// threads fails, that entry and every one after it stay, so a later run (the
// next start, or a retry) finds them again. internal/chatwire runs it at
// start.
func (c *Chat) CheckClaims(ctx context.Context) ([]StrandedClaim, error) {
	pending, err := c.claims.list()
	if err != nil {
		return nil, err
	}
	var out []StrandedClaim
	for _, p := range pending {
		stranded, err := c.claimStranded(ctx, p)
		if err != nil {
			return out, err
		}
		if stranded {
			c.reportStranded(ctx, p)
			out = append(out, StrandedClaim{Machine: p.Machine, Key: p.Key, Account: p.Account, Owner: p.Owner})
		}
		c.claims.end(p)
	}
	return out, nil
}

// claimStranded reports whether p's owner has no thread on p's machine.
func (c *Chat) claimStranded(ctx context.Context, p pendingClaim) (bool, error) {
	ts, err := c.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{p.Owner}, Machine: p.Machine, IncludeArchived: true, IncludeSettled: true})
	if err != nil {
		return false, err
	}
	for _, t := range ts {
		if t.Owner == p.Owner && t.Machine == p.Machine {
			return false, nil
		}
	}
	return true, nil
}

// reportStranded records that p was claimed without a thread. The claim stays
// with its owner: the store cannot release it.
func (c *Chat) reportStranded(ctx context.Context, p pendingClaim) {
	log.Printf("chat: an account claim on %s is held by %s with no thread behind it; it cannot be released by this version", p.Machine, p.Owner)
	e := store.AuditEntry{At: c.now().UnixMilli(), Actor: "papaya", Role: "hub", Action: "machine.claim.stranded",
		Target: p.Machine, Outcome: "conflict", Node: ""}
	if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
		log.Printf("chat: audit a stranded claim: %v", err)
	}
}

// ReleaseThread releases the account claim of t, a thread being deleted
// (threads.Config.ReleaseThread), when nothing else needs it: no other
// thread of its owner on its machine, and no claim of theirs there being
// taken now (the journal). A claim is keyed by the account's effective
// identity, which a thread does not record, so every claim of the owner on
// the machine goes together, and none while another of their threads is
// there. The journal's lock is held throughout: a creation records its claim
// in the journal (begin) before taking it, so it either is seen here and
// keeps the claim, or begins after the release and claims afresh. Safe to
// repeat.
func (c *Chat) ReleaseThread(ctx context.Context, t agent.Thread) error {
	j := &c.claims
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.loadLocked(); err != nil {
		return err
	}
	for _, p := range j.entries {
		if p.Owner == t.Owner && p.Machine == t.Machine {
			return nil
		}
	}
	ts, err := c.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{t.Owner}, Machine: t.Machine, IncludeArchived: true, IncludeSettled: true})
	if err != nil {
		return err
	}
	for _, o := range ts {
		// Another thread being deleted counts too: until its own deletion
		// confirmed its machine's side, the claim protects what may run
		// there (the manager releases deletions one at a time, so the last
		// to leave sees no other).
		if o.ID != t.ID && o.Owner == t.Owner && o.Machine == t.Machine {
			return nil
		}
	}
	n, err := c.opts.Store.ReleaseMachineAccounts(ctx, t.Machine, t.Owner)
	if err != nil {
		return err
	}
	if n > 0 {
		e := store.AuditEntry{At: c.now().UnixMilli(), Actor: "papaya", Role: "hub", Action: "machine.claim.release",
			ThreadID: t.ID, Target: t.Machine, Outcome: "ok"}
		if err := c.opts.Store.AppendAudit(ctx, e); err != nil {
			log.Printf("chat: audit a released claim: %v", err)
		}
	}
	return nil
}

// claimFailed handles a creation that failed after its claim was taken: the
// claim is reported if it is now stranded, and the journal entry goes.
func (c *Chat) claimFailed(ctx context.Context, p pendingClaim) {
	ctx = context.WithoutCancel(ctx)
	stranded, err := c.claimStranded(ctx, p)
	if err != nil || stranded {
		c.reportStranded(ctx, p)
	}
	c.claims.end(p)
}
