package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/vault"
	"github.com/martoast/papaya/internal/vault/chatgpt"
)

// Provider accounts held by the hub (docs/chat/19-providers.md, 19.13): the
// sign-ins every machine uses through Papaya.
//
//	GET    /api/chat/accounts                         the accounts, no secret
//	POST   /api/chat/accounts/signin                  start a ChatGPT sign-in: a link
//	POST   /api/chat/accounts/signin/{attempt}        finish it with the address the person was sent back to
//	PUT    /api/chat/accounts/{id}/machines/{machine} grant the account to a machine
//	DELETE /api/chat/accounts/{id}/machines/{machine} take the grant away
//	DELETE /api/chat/accounts/{id}                    remove the account
//
// Every route is the owner's only. Every change needs the Papaya page and a
// person on an enrolled device with an active session (the rule of a policy
// change), and is audited. No answer and no log line carries a token: an
// account is enrolled by the hub signing in itself, so no secret passes
// through the page at all.

// AccountOptions turn the hub's provider accounts on
// (ChatOptions.ProviderAccounts).
type AccountOptions struct {
	Vault   *vault.Vault
	ChatGPT *chatgpt.Client
	// Revoked is told which agent processes held an account that was removed
	// or whose grant was taken away, so they are stopped. The vault already
	// refuses them by the time it is called.
	Revoked func(ctx context.Context, held []vault.Holder)
}

const (
	refusalAccountsOff   = "accounts_off"
	refusalNoSuchAccount = "no_such_account"
	refusalSignInFailed  = "sign_in_failed"
	maxSignIns           = 8
)

// signIns are the started, unfinished sign-ins, in memory: a hub restart
// drops them and the person starts again.
type signIns struct {
	mu sync.Mutex
	m  map[string]signIn
}

type signIn struct {
	attempt chatgpt.Attempt
	login   string // who started it; only they may finish it
	node    string // and only from the device they started it on
	label   string
}

func (s *Server) accountsOn(w http.ResponseWriter) (*AccountOptions, bool) {
	o := s.chat.opts.ProviderAccounts
	if o == nil || o.Vault == nil {
		writeRefusal(w, http.StatusNotFound, refusalAccountsOff, "this Papaya does not hold provider accounts")
		return nil, false
	}
	return o, true
}

// approver authorises a change: a person on an enrolled device with an
// active session. It answers the refusal itself.
func (s *Server) approver(w http.ResponseWriter, r *http.Request) (connFacts, bool) {
	f, ok := factsOf(r)
	if !ok {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return f, false
	}
	c := s.chat
	s.identifyFirst(r.Context())
	c.writeGate()
	a, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
	c.gate.Unlock()
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return f, false
	}
	if !a.caller.MayApprove(c.now().UnixMilli()) {
		switch {
		case a.approval == agent.ApprovalPaused:
			writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
		case a.approval == agent.ApprovalOtherDevice && f.node != "":
			writeRefusal(w, http.StatusForbidden, refusalWorker, errWorkerDevice)
		default:
			writeRefusal(w, http.StatusForbidden, refusalNeedsSession, errNeedsPersonDevice)
		}
		return f, false
	}
	return f, true
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": o.Vault.List(), "signIn": o.ChatGPT != nil})
}

func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	var req struct {
		Driver string `json:"driver"`
		Label  string `json:"label"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Driver != agent.KindCodex || o.ChatGPT == nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"driver":"codex","label":"a name for the account"}`)
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name of at most 60 characters")
		return
	}
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	att, err := o.ChatGPT.Begin()
	var b [16]byte
	if _, rerr := rand.Read(b[:]); err != nil || rerr != nil {
		writeError(w, http.StatusInternalServerError, "the sign-in could not be started")
		return
	}
	id := hex.EncodeToString(b[:])
	c := s.chat
	now := c.now()
	c.signIns.mu.Lock()
	if c.signIns.m == nil {
		c.signIns.m = map[string]signIn{}
	}
	for k, v := range c.signIns.m {
		if now.Sub(v.attempt.StartedAt) > chatgpt.AttemptTTL {
			delete(c.signIns.m, k)
		}
	}
	full := len(c.signIns.m) >= maxSignIns
	if !full {
		c.signIns.m[id] = signIn{attempt: att, login: f.login, node: f.node, label: label}
	}
	c.signIns.mu.Unlock()
	if full {
		writeRefusal(w, http.StatusTooManyRequests, refusalForbidden, "too many sign-ins are waiting; finish or wait for one to expire")
		return
	}
	c.audit(r.Context(), f, "account.signin.start", req.Driver, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"attempt": id, "url": att.URL, "expiresAt": att.StartedAt.Add(chatgpt.AttemptTTL).UnixMilli(),
	})
}

func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	var req struct {
		Address string `json:"address"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.Address) == "" || o.ChatGPT == nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"address":"the address your browser was sent to after signing in"}`)
		return
	}
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	c := s.chat
	id := r.PathValue("attempt")
	// The attempt is used once, whatever comes of it, and only by the person
	// and device that started it.
	c.signIns.mu.Lock()
	si, found := c.signIns.m[id]
	if found && si.login == f.login && si.node == f.node {
		delete(c.signIns.m, id)
	} else {
		found = false
	}
	c.signIns.mu.Unlock()
	if !found {
		writeRefusal(w, http.StatusNotFound, refusalSignInFailed, "that sign-in is not waiting any more; start again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	done, err := o.ChatGPT.Complete(ctx, si.attempt, req.Address)
	if err != nil {
		// The package's errors are written for a person and hold no secret.
		c.auditOutcome(r.Context(), f, "account.signin", agent.KindCodex, "denied")
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, strings.TrimPrefix(err.Error(), "chatgpt: "))
		return
	}
	in, err := o.Vault.Enroll(f.login, vault.NewAccount{
		Driver: agent.KindCodex, Kind: vault.KindSubscription, Label: si.label, Identity: providers.MaskEmail(done.Email),
		RefreshToken: done.RefreshToken, AccessToken: done.AccessToken, ExpiresAt: done.ExpiresAt,
		AccountID: done.Subject, ClientID: done.ClientID,
	})
	if err != nil {
		// Signed in at the provider and not stored: end it there, so no
		// sign-in exists that nobody holds.
		o.ChatGPT.Revoke(context.WithoutCancel(ctx), vault.Stored{ClientID: done.ClientID, RefreshToken: done.RefreshToken})
		c.auditOutcome(r.Context(), f, "account.signin", agent.KindCodex, "denied")
		writeError(w, http.StatusInternalServerError, "the sign-in worked but could not be stored; nothing was kept")
		return
	}
	c.audit(r.Context(), f, "account.enroll", in.ID, 0)
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) setAccountGrant(granted bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		o, ok := s.accountsOn(w)
		st := s.store()
		if !ok {
			return
		}
		if st == nil {
			writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
			return
		}
		f, ok := s.approver(w, r)
		if !ok {
			return
		}
		// A grant names a machine chat may run on; taking one away is always
		// possible, also for a machine since removed from the setup.
		name := r.PathValue("machine")
		if m, found := configuredMachine(st.Get().Machines, name); found {
			name = m.Name
		} else if granted {
			writeRefusal(w, http.StatusBadRequest, refusalUnknownMachine, fmt.Sprintf("%q is not a configured machine", clipText(name, 80)))
			return
		}
		id := r.PathValue("id")
		// The vault denies durably first; only then are processes stopped.
		held, err := o.Vault.SetGrant(f.login, id, name, granted)
		s.accountChanged(w, r, f, o, map[bool]string{true: "account.grant", false: "account.revoke"}[granted], id+"@"+name, held, err)
	}
}

func (s *Server) removeAccount(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	held, err := o.Vault.Remove(f.login, id)
	s.accountChanged(w, r, f, o, "account.remove", id, held, err)
}

func (s *Server) accountChanged(w http.ResponseWriter, r *http.Request, f connFacts, o *AccountOptions, action, target string, held []vault.Holder, err error) {
	c := s.chat
	switch {
	case errors.Is(err, vault.ErrNotFound):
		c.auditOutcome(r.Context(), f, action, target, "denied")
		writeRefusal(w, http.StatusNotFound, refusalNoSuchAccount, "no such account")
		return
	case err != nil:
		c.auditOutcome(r.Context(), f, action, target, "denied")
		writeError(w, http.StatusInternalServerError, "the change could not be stored; nothing changed")
		return
	}
	c.audit(r.Context(), f, action, target, 0)
	if len(held) > 0 && o.Revoked != nil {
		o.Revoked(context.WithoutCancel(r.Context()), held)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": o.Vault.List(), "stopping": len(held),
		// What a removal cannot undo, said every time (the review's condition).
		"note": "A token already handed to a machine keeps working until it expires, up to about an hour.",
	})
}

// auditOutcome is audit with an outcome other than ok.
func (c *Chat) auditOutcome(ctx context.Context, f connFacts, action, target, outcome string) {
	role := "admin"
	if f.member {
		role = "member"
	}
	e := store.AuditEntry{At: c.now().UnixMilli(), Actor: f.login, Role: role, Action: action, Target: target, Outcome: outcome, Node: f.node}
	if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
		log.Printf("chat: audit %s: %v", action, err)
	}
}

// hubAccountUsable checks the account a new thread names: empty (the
// machine's own sign-in), or a hub account of the thread's agent granted to
// the machine (its configured name). It returns the refusal, or "".
func (s *Server) hubAccountUsable(account, agentKind, machine string) string {
	if account == "" {
		return ""
	}
	id, ok := agent.HubAccountID(account)
	if !ok {
		return "account must name a hub account (hub:<id>), or be empty for the machine's own sign-in"
	}
	o := s.chat.opts.ProviderAccounts
	if o == nil || o.Vault == nil {
		return "this Papaya does not hold accounts"
	}
	for _, in := range o.Vault.For(agentKind, machine) {
		if in.ID == id {
			if in.State == vault.StateNeedsSignIn {
				return "that account needs a new sign-in; add it again in Settings > Accounts"
			}
			return ""
		}
	}
	return "that account is not one of this Papaya's " + agentKind + " accounts allowed on " + machine
}
