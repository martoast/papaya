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
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/vault"
	"github.com/martoast/papaya/internal/vault/chatgpt"
	geminivault "github.com/martoast/papaya/internal/vault/gemini"
)

// Provider accounts held by the hub (docs/chat/19-providers.md, 19.13): the
// sign-ins every machine uses through Papaya.
//
//	GET    /api/chat/accounts                         the accounts, no secret
//	POST   /api/chat/accounts/signin                  start a ChatGPT sign-in (machine-assisted or paste-back link)
//	POST   /api/chat/accounts/token                   enroll a Claude setup token (admin, browser-only, approver-checked)
//	GET    /api/chat/accounts/signin/{attempt}        poll a machine-assisted sign-in
//	DELETE /api/chat/accounts/signin/{attempt}        cancel a waiting sign-in and close any remote listener
//	POST   /api/chat/accounts/signin/{attempt}        finish a paste-back sign-in with the callback address
//	PUT    /api/chat/accounts/{id}/machines/{machine} grant the account to a machine
//	DELETE /api/chat/accounts/{id}/machines/{machine} take the grant away
//	PATCH  /api/chat/accounts/{id}                    rename the account
//	DELETE /api/chat/accounts/{id}                    remove the account
//
// Every route is the owner's only. Every change needs the Papaya page and a
// person on an enrolled device with an active session (the rule of a policy
// change), and is audited. No answer and no log line carries a token: an
// account is enrolled by the hub signing in itself, so no secret passes
// through the page at all.

// SignInAttempt is one started browser-based provider sign-in. Opaque holds
// provider-specific state (such as a PKCE verifier) and never leaves the hub.
type SignInAttempt struct {
	URL       string
	StartedAt time.Time
	TTL       time.Duration
	Opaque    any
}

// SignInProvider is the generic authorize URL + callback + exchange shape
// for browser-based provider sign-ins (ChatGPT today; Claude/Gemini later).
type SignInProvider interface {
	// Begin starts a sign-in. When port > 0, redirect_uri targets 127.0.0.1:port;
	// when port == 0, the provider picks an ephemeral loopback port.
	Begin(port int) (SignInAttempt, error)
	// Complete validates callbackURL against attempt, exchanges the code, and
	// returns the vault.NewAccount ready to enroll.
	Complete(ctx context.Context, attempt SignInAttempt, callbackURL, label string) (vault.NewAccount, error)
	// Revoke undoes a completed sign-in if vault enrollment failed.
	Revoke(ctx context.Context, acc vault.NewAccount)
}

type chatgptSignInProvider struct{ c *chatgpt.Client }

func (p chatgptSignInProvider) Begin(port int) (SignInAttempt, error) {
	var (
		att chatgpt.Attempt
		err error
	)
	if port > 0 {
		att, err = p.c.BeginOnPort(port)
	} else {
		att, err = p.c.Begin()
	}
	if err != nil {
		return SignInAttempt{}, err
	}
	return SignInAttempt{URL: att.URL, StartedAt: att.StartedAt, TTL: chatgpt.AttemptTTL, Opaque: att}, nil
}

func (p chatgptSignInProvider) Complete(ctx context.Context, attempt SignInAttempt, callbackURL, label string) (vault.NewAccount, error) {
	att, ok := attempt.Opaque.(chatgpt.Attempt)
	if !ok {
		return vault.NewAccount{}, errors.New("that sign-in could not be matched; start again")
	}
	done, err := p.c.Complete(ctx, att, callbackURL)
	if err != nil {
		return vault.NewAccount{}, errors.New(strings.TrimPrefix(err.Error(), "chatgpt: "))
	}
	return vault.NewAccount{
		Driver: agent.KindCodex, Kind: vault.KindSubscription, Label: label, Identity: providers.MaskEmail(done.Email),
		RefreshToken: done.RefreshToken, AccessToken: done.AccessToken, ExpiresAt: done.ExpiresAt,
		AccountID: done.Subject, ClientID: done.ClientID,
	}, nil
}

func (p chatgptSignInProvider) Revoke(ctx context.Context, acc vault.NewAccount) {
	p.c.Revoke(ctx, vault.Stored{ClientID: acc.ClientID, RefreshToken: acc.RefreshToken})
}

// MachineSignInSession is a loopback sign-in listener running on a remote
// machine via papaya-runner.
type MachineSignInSession interface {
	ListenPort() int
	Open(ctx context.Context, authorizeURL string, ttl time.Duration, noOpen bool) (runner.SignInOpened, error)
	Wait(ctx context.Context) (string, error)
	Close() error
}

// AccountOptions turn the hub's provider accounts on
// (ChatOptions.ProviderAccounts).
type AccountOptions struct {
	Vault   *vault.Vault
	ChatGPT *chatgpt.Client
	Gemini  *geminivault.Client
	// Providers registers additional browser sign-in providers by driver name
	// (optional; ChatGPT is wired automatically for agent.KindCodex).
	Providers map[string]SignInProvider
	// Revoked is told which agent processes held an account that was removed
	// or whose grant was taken away, so they are stopped. The vault already
	// refuses them by the time it is called.
	Revoked func(ctx context.Context, held []vault.Holder)
	// BeginMachineSignIn starts `papaya-runner signin` on a verified machine
	// target. Nil disables machine-assisted sign-in (paste-back remains).
	BeginMachineSignIn func(ctx context.Context, target runner.Target) (MachineSignInSession, error)
	// ReadMachineToken reads a CLI sign-in token file on a verified machine
	// target via `papaya-runner read-token <driver>`.
	ReadMachineToken func(ctx context.Context, target runner.Target, driver string) ([]byte, error)
}

func signInProvider(o *AccountOptions, driver string) SignInProvider {
	if o == nil {
		return nil
	}
	if p := o.Providers[driver]; p != nil {
		return p
	}
	if driver == agent.KindCodex && o.ChatGPT != nil {
		return chatgptSignInProvider{o.ChatGPT}
	}
	return nil
}

const (
	refusalAccountsOff   = "accounts_off"
	refusalNoSuchAccount = "no_such_account"
	refusalSignInFailed  = "sign_in_failed"
	refusalNoGUISession  = "no_gui_session"
	refusalOpenFailed    = "open_failed"
	maxSignIns           = 8
)

// signIns are the started, unfinished sign-ins, in memory: a hub restart
// drops them and the person starts again.
type signIns struct {
	mu          sync.Mutex
	m           map[string]*signIn
	lastMachine string
}

type signIn struct {
	driver  string
	prov    SignInProvider
	attempt SignInAttempt
	login   string // who started it; only they may finish/poll/cancel it
	node    string // and only from the device they started it on
	label   string
	mode    string // "manual" | "machine"
	machine string
	status  string // "waiting" | "done" | "failed" | "expired"
	account *vault.Info
	errMsg  string
	cancel  func()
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

// atAccountWrite runs write, the durable account change of a browser
// request, as a policy change under the gate's write side, after the
// caller's authority was checked again there: still an admin, on an
// enrolled device with a live session, under the current policy
// (reviews/account-token-67feeb5.md, claude-accounts-201a17f.md 5). The
// check made before the request's body was read does not cover a write
// made later. The host operator's path (f.operator) is authorised by its own
// handler. On a refusal it answers the request and reports false; the
// write's own error is returned for the caller to answer.
func (s *Server) atAccountWrite(w http.ResponseWriter, r *http.Request, f connFacts, write func() error) (bool, error) {
	if f.operator {
		return true, write()
	}
	c := s.chat
	if h := c.beforeAccountWrite; h != nil {
		h()
	}
	s.identifyFirst(r.Context())
	c.writeGate()
	defer c.gate.Unlock()
	a, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
	if err != nil || a.sc.member || !a.caller.MayApprove(c.now().UnixMilli()) {
		c.auditOutcome(r.Context(), f, "account.change", r.URL.Path, "denied")
		writeRefusal(w, http.StatusForbidden, refusalNeedsSession, errAccessChangedAccount)
		return false, nil
	}
	var werr error
	if err := c.policyChangeLocked(r.Context(), func(int64) error { werr = write(); return nil }); err != nil {
		writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
		return false, nil
	}
	return true, werr
}

// errAccessChangedAccount: the caller's authority ended while the request
// was on its way; nothing was changed.
const errAccessChangedAccount = "your session or access changed before this was saved; nothing was changed"

func (s *Server) currentMachineFor(r *http.Request) string {
	f, ok := factsOf(r)
	if !ok || f.node == "" {
		return ""
	}
	st := s.store()
	if st == nil {
		return ""
	}
	machines := st.Get().Machines
	for _, rec := range st.MachineIDs() {
		if rec.NodeID != "" && rec.NodeID == f.node {
			if m, found := configuredMachine(machines, rec.Host); found {
				return m.Name
			}
		}
	}
	return ""
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	s.chat.signIns.mu.Lock()
	last := s.chat.signIns.lastMachine
	s.chat.signIns.mu.Unlock()
	hasSignIn := o.ChatGPT != nil || len(o.Providers) > 0
	resp := map[string]any{
		"accounts":      o.Vault.List(),
		"signIn":        hasSignIn,
		"machineSignIn": hasSignIn && o.BeginMachineSignIn != nil,
	}
	if cur := s.currentMachineFor(r); cur != "" {
		resp["currentMachine"] = cur
	}
	if last != "" {
		resp["lastMachine"] = last
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	var req struct {
		Driver  string `json:"driver"`
		Label   string `json:"label"`
		Machine string `json:"machine"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"driver":"codex","label":"a name for the account"}`)
		return
	}
	prov := signInProvider(o, req.Driver)
	if prov == nil {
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
	machineName := strings.TrimSpace(req.Machine)
	if machineName != "" {
		s.startMachineSignIn(w, r, o, prov, f, req.Driver, label, machineName, false)
		return
	}

	att, err := prov.Begin(0)
	var b [16]byte
	if _, rerr := rand.Read(b[:]); err != nil || rerr != nil {
		writeError(w, http.StatusInternalServerError, "the sign-in could not be started")
		return
	}
	id := hex.EncodeToString(b[:])
	c := s.chat
	now := c.now()
	c.signIns.mu.Lock()
	s.pruneSignInsLocked(now)
	full := len(c.signIns.m) >= maxSignIns
	if !full {
		c.signIns.m[id] = &signIn{driver: req.Driver, prov: prov, attempt: att, login: f.login, node: f.node, label: label, mode: "manual", status: "waiting"}
	}
	c.signIns.mu.Unlock()
	if full {
		writeRefusal(w, http.StatusTooManyRequests, refusalForbidden, "too many sign-ins are waiting; finish or wait for one to expire")
		return
	}
	c.audit(r.Context(), f, "account.signin.start", req.Driver, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"attempt": id, "mode": "manual", "url": att.URL, "expiresAt": att.StartedAt.Add(att.TTL).UnixMilli(),
	})
}

func (s *Server) pruneSignInsLocked(now time.Time) {
	c := s.chat
	if c.signIns.m == nil {
		c.signIns.m = map[string]*signIn{}
	}
	for k, v := range c.signIns.m {
		ttl := v.attempt.TTL
		if ttl <= 0 {
			ttl = chatgpt.AttemptTTL
		}
		if now.Sub(v.attempt.StartedAt) > ttl {
			if v.cancel != nil {
				v.cancel()
			}
			delete(c.signIns.m, k)
		}
	}
}

func (s *Server) startMachineSignIn(w http.ResponseWriter, r *http.Request, o *AccountOptions, prov SignInProvider, f connFacts, driver, label, machineName string, noOpen bool) {
	if o.BeginMachineSignIn == nil {
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, "one-tap sign-in on a machine is not enabled on this hub; use paste-back")
		return
	}
	st := s.store()
	if st == nil {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
		return
	}
	m, found := configuredMachine(st.Get().Machines, machineName)
	if !found {
		writeRefusal(w, http.StatusBadRequest, refusalUnknownMachine, fmt.Sprintf("%s is not one of this Papaya's machines; add it with Papaya's join line (Settings > Machines)", clipText(machineName, 80)))
		return
	}
	canon, mid, err := s.canonicalTarget(r.Context(), m.Name)
	if err != nil {
		writeRefusal(w, http.StatusConflict, refusalSignInFailed, err.Error())
		return
	}
	user := s.sshUserFor(canon)
	if user == "" {
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, fmt.Sprintf("%s has no SSH account configured; set one in machine settings or paste the link manually", canon))
		return
	}

	c := s.chat
	c.signIns.mu.Lock()
	s.pruneSignInsLocked(c.now())
	full := len(c.signIns.m) >= maxSignIns
	c.signIns.mu.Unlock()
	if full {
		writeRefusal(w, http.StatusTooManyRequests, refusalForbidden, "too many sign-ins are waiting; finish or wait for one to expire")
		return
	}

	sess, err := o.BeginMachineSignIn(r.Context(), runner.Target{Host: claimKey(mid), User: user})
	if err != nil {
		msg := fmt.Sprintf("could not reach %s; pick another machine or paste the link manually", canon)
		if errors.Is(err, runner.ErrRunnerMissing) || errors.Is(err, runner.ErrSignInUnsupported) {
			msg = fmt.Sprintf("papaya-runner on %s needs an update; pick another machine or paste the link manually", canon)
		}
		writeRefusal(w, http.StatusServiceUnavailable, refusalSignInFailed, msg)
		return
	}

	att, err := prov.Begin(sess.ListenPort())
	var b [16]byte
	if _, rerr := rand.Read(b[:]); err != nil || rerr != nil {
		_ = sess.Close()
		writeError(w, http.StatusInternalServerError, "the sign-in could not be started")
		return
	}

	opened, err := sess.Open(r.Context(), att.URL, att.TTL, noOpen)
	if err != nil {
		_ = sess.Close()
		writeRefusal(w, http.StatusServiceUnavailable, refusalSignInFailed, fmt.Sprintf("could not open the sign-in on %s; pick another machine or paste the link manually", canon))
		return
	}
	if !opened.Opened {
		_ = sess.Close()
		if opened.Reason == runner.SignInReasonNoGUISession {
			writeRefusal(w, http.StatusConflict, refusalNoGUISession, fmt.Sprintf("nobody is logged in on %s", canon))
			return
		}
		writeRefusal(w, http.StatusBadRequest, refusalOpenFailed, fmt.Sprintf("could not open a browser on %s; pick another machine or paste the link manually", canon))
		return
	}

	id := hex.EncodeToString(b[:])
	waitCtx, cancelWait := context.WithTimeout(c.ctx, att.TTL)
	cancel := func() {
		cancelWait()
		_ = sess.Close()
	}
	si := &signIn{
		driver:  driver,
		prov:    prov,
		attempt: att,
		login:   f.login,
		node:    f.node,
		label:   label,
		mode:    "machine",
		machine: canon,
		status:  "waiting",
		cancel:  cancel,
	}

	c.signIns.mu.Lock()
	s.pruneSignInsLocked(c.now())
	if len(c.signIns.m) >= maxSignIns {
		c.signIns.mu.Unlock()
		cancel()
		writeRefusal(w, http.StatusTooManyRequests, refusalForbidden, "too many sign-ins are waiting; finish or wait for one to expire")
		return
	}
	c.signIns.m[id] = si
	c.signIns.mu.Unlock()

	go s.awaitMachineSignIn(waitCtx, id, f, o, prov, driver, sess, att, label, canon)

	c.audit(r.Context(), f, "account.signin.start", driver+"@"+canon, 0)
	resp := map[string]any{
		"attempt":   id,
		"mode":      "machine",
		"machine":   canon,
		"expiresAt": att.StartedAt.Add(att.TTL).UnixMilli(),
	}
	if noOpen {
		resp["url"] = att.URL
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) awaitMachineSignIn(waitCtx context.Context, id string, f connFacts, o *AccountOptions, prov SignInProvider, driver string, sess MachineSignInSession, att SignInAttempt, label, machine string) {
	defer sess.Close()
	c := s.chat
	cbURL, err := sess.Wait(waitCtx)
	if err != nil {
		c.signIns.mu.Lock()
		if si, ok := c.signIns.m[id]; ok && si.status == "waiting" {
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				si.status = "expired"
			} else if waitCtx.Err() != nil {
				delete(c.signIns.m, id)
			} else {
				si.status = "failed"
				si.errMsg = "the sign-in on " + si.machine + " ended before it finished; start again"
			}
		}
		c.signIns.mu.Unlock()
		return
	}

	completeCtx, cancel := context.WithTimeout(c.ctx, 60*time.Second)
	defer cancel()
	acc, err := prov.Complete(completeCtx, att, cbURL, label)
	if err != nil {
		c.auditOutcome(completeCtx, f, "account.signin", driver, "denied")
		c.signIns.mu.Lock()
		if si, ok := c.signIns.m[id]; ok && si.status == "waiting" {
			si.status = "failed"
			si.errMsg = err.Error()
			si.attempt = SignInAttempt{StartedAt: att.StartedAt, TTL: att.TTL}
		}
		c.signIns.mu.Unlock()
		return
	}

	// Enrolled as AllMachines by default: pooled across the team.
	in, err := o.Vault.Enroll(f.login, acc)
	if err != nil {
		prov.Revoke(context.WithoutCancel(completeCtx), acc)
		c.auditOutcome(completeCtx, f, "account.signin", driver, "denied")
		c.signIns.mu.Lock()
		if si, ok := c.signIns.m[id]; ok && si.status == "waiting" {
			si.status = "failed"
			si.errMsg = "the sign-in worked but could not be stored; nothing was kept"
			si.attempt = SignInAttempt{StartedAt: att.StartedAt, TTL: att.TTL}
		}
		c.signIns.mu.Unlock()
		return
	}

	c.audit(completeCtx, f, "account.enroll", in.ID, 0)
	c.signIns.mu.Lock()
	c.signIns.lastMachine = machine
	if si, ok := c.signIns.m[id]; ok && si.status == "waiting" {
		si.status = "done"
		si.account = &in
		si.attempt = SignInAttempt{StartedAt: att.StartedAt, TTL: att.TTL}
	}
	c.signIns.mu.Unlock()
}

func (s *Server) pollSignIn(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.accountsOn(w); !ok {
		return
	}
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	s.pollSignInFor(w, r, f)
}

func (s *Server) pollSignInFor(w http.ResponseWriter, r *http.Request, f connFacts) {
	c := s.chat
	id := r.PathValue("attempt")
	now := c.now()

	c.signIns.mu.Lock()
	si, found := c.signIns.m[id]
	if !found || si.login != f.login || si.node != f.node {
		c.signIns.mu.Unlock()
		writeRefusal(w, http.StatusNotFound, refusalSignInFailed, "that sign-in is not waiting any more; start again")
		return
	}
	status := si.status
	machine := si.machine
	ttl := si.attempt.TTL
	if ttl <= 0 {
		ttl = chatgpt.AttemptTTL
	}
	expiresAt := si.attempt.StartedAt.Add(ttl).UnixMilli()
	var acct *vault.Info
	var errMsg string
	if status == "waiting" && now.Sub(si.attempt.StartedAt) > ttl {
		status = "expired"
		if si.cancel != nil {
			si.cancel()
		}
		delete(c.signIns.m, id)
	} else if status != "waiting" {
		acct = si.account
		errMsg = si.errMsg
		delete(c.signIns.m, id)
	}
	c.signIns.mu.Unlock()

	resp := map[string]any{"status": status, "machine": machine, "expiresAt": expiresAt}
	if acct != nil {
		resp["account"] = acct
	}
	if errMsg != "" {
		resp["error"] = errMsg
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) cancelSignIn(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.accountsOn(w); !ok {
		return
	}
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	s.cancelSignInFor(w, r, f)
}

func (s *Server) cancelSignInFor(w http.ResponseWriter, r *http.Request, f connFacts) {
	c := s.chat
	id := r.PathValue("attempt")
	var cancel func()
	c.signIns.mu.Lock()
	if si, found := c.signIns.m[id]; found && si.login == f.login && si.node == f.node {
		cancel = si.cancel
		delete(c.signIns.m, id)
	}
	c.signIns.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.WriteHeader(http.StatusNoContent)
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
	var cancel func()
	c.signIns.mu.Lock()
	si, found := c.signIns.m[id]
	if found && si.login == f.login && si.node == f.node {
		cancel = si.cancel
		delete(c.signIns.m, id)
	} else {
		found = false
	}
	c.signIns.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if !found {
		writeRefusal(w, http.StatusNotFound, refusalSignInFailed, "that sign-in is not waiting any more; start again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	acc, err := si.prov.Complete(ctx, si.attempt, req.Address, si.label)
	if err != nil {
		c.auditOutcome(r.Context(), f, "account.signin", si.driver, "denied")
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, err.Error())
		return
	}
	var in vault.Info
	ok, err = s.atAccountWrite(w, r, f, func() error {
		var e error
		in, e = o.Vault.Enroll(f.login, acc)
		return e
	})
	if !ok {
		si.prov.Revoke(context.WithoutCancel(ctx), acc)
		return
	}
	if err != nil {
		// Signed in at the provider and not stored: end it there, so no
		// sign-in exists that nobody holds.
		si.prov.Revoke(context.WithoutCancel(ctx), acc)
		c.auditOutcome(r.Context(), f, "account.signin", si.driver, "denied")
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
		var held []vault.Holder
		ok, err := s.atAccountWrite(w, r, f, func() error {
			var e error
			held, e = o.Vault.SetGrant(f.login, id, name, granted)
			return e
		})
		if !ok {
			return
		}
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
	var held []vault.Holder
	ok, err := s.atAccountWrite(w, r, f, func() error {
		var e error
		held, e = o.Vault.Remove(f.login, id)
		return e
	})
	if !ok {
		return
	}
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
	switch {
	case f.operator:
		role = "operator"
	case f.member:
		role = "member"
	}
	e := store.AuditEntry{At: c.now().UnixMilli(), Actor: f.login, Role: role, Action: action, Target: target, Outcome: outcome, Node: f.node}
	if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
		log.Printf("chat: audit %s: %v", action, err)
	}
}

// OperatorHandler serves local hub-host operator commands (`papaya accounts ...`)
// over a private 0600 Unix socket in the state directory. Never mount on TCP or
// the tailnet listener. Every mutating action is audited with actor/role "operator".
func (s *Server) OperatorHandler() http.Handler {
	opFacts := connFacts{login: "operator", node: "operator", operator: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /operator/accounts", s.listAccounts)
	mux.HandleFunc("PUT /operator/voice/devices", s.operatorVoiceDevice)
	mux.HandleFunc("POST /operator/accounts/signin", func(w http.ResponseWriter, r *http.Request) {
		o, ok := s.accountsOn(w)
		if !ok {
			return
		}
		var req struct {
			Driver  string `json:"driver"`
			Label   string `json:"label"`
			Machine string `json:"machine"`
			NoOpen  bool   `json:"noOpen"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"driver":"codex","label":"ChatGPT","machine":"<name>"}`)
			return
		}
		prov := signInProvider(o, req.Driver)
		if prov == nil {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, fmt.Sprintf("unsupported driver %q", clipText(req.Driver, 40)))
			return
		}
		label := strings.TrimSpace(req.Label)
		if label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name of at most 60 characters")
			return
		}
		machineName := strings.TrimSpace(req.Machine)
		if machineName == "" {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, "missing machine name (--on <machine>)")
			return
		}
		s.startMachineSignIn(w, r, o, prov, opFacts, req.Driver, label, machineName, req.NoOpen)
	})
	mux.HandleFunc("GET /operator/accounts/signin/{attempt}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.accountsOn(w); !ok {
			return
		}
		s.pollSignInFor(w, r, opFacts)
	})
	mux.HandleFunc("DELETE /operator/accounts/signin/{attempt}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.accountsOn(w); !ok {
			return
		}
		s.cancelSignInFor(w, r, opFacts)
	})
	mux.HandleFunc("DELETE /operator/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		o, ok := s.accountsOn(w)
		if !ok {
			return
		}
		id := r.PathValue("id")
		held, err := o.Vault.Remove(opFacts.login, id)
		s.accountChanged(w, r, opFacts, o, "account.remove", id, held, err)
	})
	mux.HandleFunc("PATCH /operator/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.renameAccountFor(w, r, opFacts)
	})
	mux.HandleFunc("POST /operator/accounts/import", func(w http.ResponseWriter, r *http.Request) {
		o, ok := s.accountsOn(w)
		if !ok {
			return
		}
		var req struct {
			Driver  string `json:"driver"`
			Label   string `json:"label"`
			Machine string `json:"machine"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"driver":"gemini","label":"Gemini","machine":"<name>"}`)
			return
		}
		if req.Driver != agent.KindGemini || o.Gemini == nil {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, fmt.Sprintf("CLI import is not supported for driver %q", clipText(req.Driver, 40)))
			return
		}
		if o.ReadMachineToken == nil {
			writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, "CLI token import is not enabled on this hub")
			return
		}
		label := strings.TrimSpace(req.Label)
		if label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name of at most 60 characters")
			return
		}
		machineName := strings.TrimSpace(req.Machine)
		if machineName == "" {
			writeRefusal(w, http.StatusBadRequest, refusalForbidden, "missing machine name (--on <machine>)")
			return
		}
		st := s.store()
		if st == nil {
			writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
			return
		}
		m, found := configuredMachine(st.Get().Machines, machineName)
		if !found {
			writeRefusal(w, http.StatusBadRequest, refusalUnknownMachine, fmt.Sprintf("%s is not one of this Papaya's machines; add it with Papaya's join line (Settings > Machines)", clipText(machineName, 80)))
			return
		}
		canon, mid, err := s.canonicalTarget(r.Context(), m.Name)
		if err != nil {
			writeRefusal(w, http.StatusConflict, refusalSignInFailed, err.Error())
			return
		}
		user := s.sshUserFor(canon)
		if user == "" {
			writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, fmt.Sprintf("%s has no SSH account configured", canon))
			return
		}
		raw, err := o.ReadMachineToken(r.Context(), runner.Target{Host: claimKey(mid), User: user}, req.Driver)
		if err != nil {
			writeRefusal(w, http.StatusServiceUnavailable, refusalSignInFailed, strings.TrimPrefix(err.Error(), "runner: read-token: "))
			return
		}
		defer clear(raw)
		si, err := o.Gemini.ImportCLIToken(r.Context(), raw)
		if err != nil {
			s.chat.auditOutcome(r.Context(), opFacts, "account.signin", req.Driver, "denied")
			writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, strings.TrimPrefix(err.Error(), "gemini: "))
			return
		}
		in, err := o.Vault.Enroll(opFacts.login, vault.NewAccount{
			Driver:       agent.KindGemini,
			Kind:         vault.KindSubscription,
			Label:        label,
			Identity:     providers.MaskEmail(si.Email),
			RefreshToken: si.RefreshToken,
			AccessToken:  si.AccessToken,
			ExpiresAt:    si.ExpiresAt,
		})
		if err != nil {
			s.chat.auditOutcome(r.Context(), opFacts, "account.signin", req.Driver, "denied")
			writeError(w, http.StatusInternalServerError, "the sign-in worked but could not be stored; nothing was kept")
			return
		}
		s.chat.audit(r.Context(), opFacts, "account.enroll", in.ID, 0)
		writeJSON(w, http.StatusOK, in)
	})
	mux.HandleFunc("POST /operator/accounts/token", func(w http.ResponseWriter, r *http.Request) {
		s.enrollAccountTokenFor(w, r, opFacts, false)
	})
	return mux
}

const claudeSetupTokenPrefix = "sk-ant-oat01-"

// credentialShaped reports whether a label looks like a key or token that
// was pasted into the wrong field.
func credentialShaped(s string) bool {
	if strings.Contains(strings.ToLower(s), "sk-") {
		return true
	}
	run := 0
	for _, r := range s {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			run++
			if run >= 24 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

func (s *Server) addAccountToken(w http.ResponseWriter, r *http.Request) {
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	s.enrollAccountTokenFor(w, r, f, true)
}

func (s *Server) enrollAccountTokenFor(w http.ResponseWriter, r *http.Request, f connFacts, requireClaudePrefix bool) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	var req struct {
		Driver   string `json:"driver"`
		Label    string `json:"label"`
		Token    string `json:"token"`
		Identity string `json:"identity"`
		// Gateway: "openrouter" for an OpenRouter key (its chats run
		// against openrouter.ai); "" for an Anthropic token.
		Gateway string `json:"gateway"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"driver":"claude","label":"Claude 1","token":"<token>"}`)
		return
	}
	drv := strings.TrimSpace(req.Driver)
	if drv != agent.KindClaude {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "static token enrollment is supported for driver \"claude\" only")
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") || credentialShaped(label) {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name of at most 60 characters (not a key or token)")
		return
	}
	tok := strings.TrimSpace(req.Token)
	if tok == "" || !runner.CredTokenValid([]byte(tok)) {
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, "token is empty or contains invalid characters")
		return
	}
	gateway := strings.TrimSpace(req.Gateway)
	if gateway != "" && gateway != vault.GatewayOpenRouter {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `gateway must be "openrouter" or empty`)
		return
	}
	if gateway == vault.GatewayOpenRouter && (!strings.HasPrefix(tok, "sk-or-") || len(tok) < 20) {
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, "that does not look like an OpenRouter key (expected sk-or-…)")
		return
	}
	if gateway == "" && requireClaudePrefix && (!strings.HasPrefix(tok, claudeSetupTokenPrefix) || len(tok) < len(claudeSetupTokenPrefix)+8) {
		writeRefusal(w, http.StatusBadRequest, refusalSignInFailed, "that does not look like a Claude setup token (expected sk-ant-oat01-…)")
		return
	}
	identity := strings.TrimSpace(req.Identity)
	if !f.operator {
		// The browser route never stores an identity the caller typed: it
		// stays unknown until the provider confirms one.
		identity = ""
	}
	var in vault.Info
	ok, err := s.atAccountWrite(w, r, f, func() error {
		var e error
		in, e = o.Vault.Enroll(f.login, vault.NewAccount{
			Driver:   drv,
			Kind:     vault.KindAPIKey,
			Label:    label,
			Identity: identity,
			APIKey:   tok,
			Gateway:  gateway,
		})
		return e
	})
	if !ok {
		return
	}
	if err != nil {
		s.chat.auditOutcome(r.Context(), f, "account.enroll", drv, "denied")
		writeError(w, http.StatusInternalServerError, "the token could not be stored; nothing was kept")
		return
	}
	s.chat.audit(r.Context(), f, "account.enroll", in.ID, 0)
	if s.chat.opts.Providers != nil {
		s.chat.BroadcastProviders(s.chat.opts.Providers.Snapshot())
	}
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) renameAccount(w http.ResponseWriter, r *http.Request) {
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	s.renameAccountFor(w, r, f)
}

func (s *Server) renameAccountFor(w http.ResponseWriter, r *http.Request, f connFacts) {
	o, ok := s.accountsOn(w)
	if !ok {
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"label":"Claude 1"}`)
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name of at most 60 characters")
		return
	}
	if credentialShaped(label) {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, "the account needs a name, not a key or token")
		return
	}
	id := r.PathValue("id")
	var in vault.Info
	ok, err := s.atAccountWrite(w, r, f, func() error {
		var e error
		in, e = o.Vault.Rename(f.login, id, label)
		return e
	})
	if !ok {
		return
	}
	switch {
	case errors.Is(err, vault.ErrNotFound):
		writeRefusal(w, http.StatusNotFound, refusalNoSuchAccount, "no such account")
		return
	case errors.Is(err, vault.ErrInvalid):
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not rename the account")
		return
	}
	s.chat.audit(r.Context(), f, "account.rename", id, 0)
	if s.chat.opts.Providers != nil {
		s.chat.BroadcastProviders(s.chat.opts.Providers.Snapshot())
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": in, "accounts": o.Vault.List()})
}

// hubAccountUsable checks the account a new thread names: empty (the
// machine's own sign-in), or a hub account of the thread's agent granted to
// the machine (its configured name). It returns the refusal, or "".
func (s *Server) hubAccountUsable(account, agentKind, machine string) string {
	return hubAccountUsable(s.chat.opts.ProviderAccounts, account, agentKind, machine)
}

// SwitchCheck judges a thread's switch to another agent and account
// (threads.Config.SwitchCheck) as a new thread's are judged: a hub account
// must be one of this Papaya's for that agent, allowed on the thread's
// machine, and signed in. The machine's own sign-in is checked when the
// agent starts there.
func (c *Chat) SwitchCheck(ctx context.Context, caller agent.Caller, t agent.Thread, kind, account string) string {
	// A chat's default runs on its owner's quota: the hub's accounts for an
	// admin, or the owner's own (P1). Another person's account is for one
	// message of theirs (DriverCheck).
	payer, msg := c.payerOf(ctx, t.Owner, t, account)
	if msg != "" {
		if owner, hub, _ := c.accountOwner(account); hub && owner == "" {
			return errPooledForMember
		}
		return msg
	}
	if !strings.EqualFold(payer, t.Owner) {
		return "a chat's own model runs on its owner's accounts"
	}
	return hubAccountUsable(c.opts.ProviderAccounts, account, kind, c.MachineState(t.Machine).Name)
}

// PooledAccounts reports whether owner's chats may run on the hub's
// accounts: an admin's may; a team member's never (a reusable credential
// handed to a member-controlled account can be copied out of Papaya;
// reviews/team-mode-requirements.md, "pooled provider access"). A member's
// chat runs on its machine's own sign-in.
func (c *Chat) PooledAccounts(owner string) bool {
	if c == nil {
		return false
	}
	s := c.srv.Load()
	if s == nil || owner == "" {
		return false
	}
	if st := s.store(); st != nil && st.IsMember(owner) {
		return false
	}
	return s.auth == nil || s.auth.IsAdmin(owner)
}

// errPooledForMember is the refusal of a hub account for a member's chat.
const errPooledForMember = "the hub's accounts are the admin's; your chats use the machine's own sign-in"

func hubAccountUsable(o *AccountOptions, account, agentKind, machine string) string {
	if account == "" {
		return ""
	}
	id, ok := agent.HubAccountID(account)
	if !ok {
		return "account must name a hub account (hub:<id>), or be empty for the machine's own sign-in"
	}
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
