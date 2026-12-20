package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/vault"
)

// Who pays for a turn (Alex, 2026-12-19: teammates bring their own accounts;
// a shared chat bills "either": the collaborator may use the owner's quota,
// or their own account). A hub account has an owner (vault Info.Owner): ""
// for the hub's own, which are its admins'; a person's login for one they
// added themselves. The payer of a turn is the account's owner (the chat's
// owner for the machine's own sign-in or the hub's accounts). A person may
// spend only their own accounts, or, as the chat's owner or its
// collaborator, the owner's quota. A teammate's own account runs on the
// owner's machine only when the owner allowed it on the share
// (Share.AllowSeat) and the owner is an admin (the machine is an admin's).

// accountOwner is a hub account's owner ("" for the hub's own) and whether it
// exists; the machine's own sign-in is not a hub account.
func (c *Chat) accountOwner(account string) (string, bool, bool) {
	id, hub := agent.HubAccountID(account)
	if !hub {
		return "", false, true
	}
	o := c.opts.ProviderAccounts
	if o == nil || o.Vault == nil {
		return "", true, false
	}
	in, ok := o.Vault.Get(id)
	return in.Owner, true, ok
}

// senderOf is the person a caller is: the person, or a teammate writing in
// a chat shared with them on this Papaya.
func senderOf(caller agent.Caller) string {
	if l := caller.Linked; l != nil && l.Person && l.Link == localShareLink {
		return l.Owner
	}
	if caller.Linked != nil {
		return ""
	}
	return caller.Login
}

// DriverCheck is threads.Config.DriverCheck: the payer of driver d for
// caller on chat t, or why it may not be used.
func (c *Chat) DriverCheck(ctx context.Context, caller agent.Caller, t agent.Thread, d agent.Driver) (string, string) {
	who := senderOf(caller)
	if who == "" {
		return "", "only a person chooses the model a message is answered with"
	}
	payer, msg := c.payerOf(ctx, who, t, d.Account)
	if msg != "" {
		return "", msg
	}
	if msg := hubAccountUsable(c.opts.ProviderAccounts, d.Account, d.Agent, c.MachineState(t.Machine).Name); msg != "" {
		return "", msg
	}
	return payer, ""
}

// payerOf is who pays when who uses account on chat t, or the refusal.
func (c *Chat) payerOf(ctx context.Context, who string, t agent.Thread, account string) (string, string) {
	owner, hub, ok := c.accountOwner(account)
	switch {
	case !hub:
		return t.Owner, "" // the machine's own sign-in: the owner's
	case !ok:
		return "", "that account is no longer on this Papaya"
	case owner == "":
		// The hub's own accounts: the admins', for an admin's chat.
		if !c.PooledAccounts(t.Owner) {
			return "", errPooledForMember
		}
		return t.Owner, ""
	case !strings.EqualFold(owner, who):
		return "", "that account is someone else's: you may use your own accounts, or the chat owner's"
	case strings.EqualFold(owner, t.Owner):
		return t.Owner, ""
	}
	// A teammate's own account on the owner's chat.
	if !c.PooledAccounts(t.Owner) {
		return "", "your own account runs only on chats of the Papaya's admins"
	}
	allowed, consented := c.seatState(ctx, t, owner)
	if !allowed {
		return "", "the chat's owner has not allowed your own account on their machine for this share; use their quota, or ask them to allow it"
	}
	if !consented {
		return "", errSeatConsent
	}
	return owner, ""
}

// errSeatConsent: the teammate has not yet agreed to their sign-in running
// on the owner's machine (the web asks them, then records it).
const errSeatConsent = "seat-consent: confirm first that your own sign-in may run on the chat owner's machine while your turn runs"

// seatShares are the shares that make teammate login a collaborator of chat
// t whose own account the owner allowed on their machine.
func (c *Chat) seatShares(ctx context.Context, t agent.Thread, login string) []agent.Share {
	all, err := c.opts.Store.ListShares(ctx, t.Owner)
	if err != nil {
		return nil
	}
	var out []agent.Share
	for _, sh := range all {
		if sh.LinkID != localShareLink || !strings.EqualFold(sh.Login, login) || sh.Role != agent.ShareCollaborator || !sh.AllowSeat {
			continue
		}
		if (sh.Kind == "thread" && sh.TargetID == t.ID) || (sh.Kind == "project" && t.ProjectID != "" && sh.TargetID == t.ProjectID) {
			out = append(out, sh)
		}
	}
	return out
}

// seatState is whether the owner allowed teammate login's own account on
// chat t (a share that allows it), and whether she consented on it too.
func (c *Chat) seatState(ctx context.Context, t agent.Thread, login string) (allowed, consented bool) {
	for _, sh := range c.seatShares(ctx, t, login) {
		allowed = true
		if sh.SeatConsent {
			consented = true
		}
	}
	return allowed, consented
}

// TokenRefusal is why chat t's process may not be handed its account's
// credential now ("" when it may): the hub's accounts for an admin's chat
// only; a person's own account only for its own payer (Thread.Payer, or the
// owner), with the share still allowing it.
func (c *Chat) TokenRefusal(ctx context.Context, t agent.Thread) string {
	payer := t.Payer
	if payer == "" {
		payer = t.Owner
	}
	got, msg := c.payerOf(ctx, payer, t, t.Account)
	if msg != "" {
		return msg
	}
	if !strings.EqualFold(got, payer) {
		return "the account is not its payer's"
	}
	return ""
}

// DefaultAccountFor reports whether hub account in may be owner's chats'
// default: the hub's own for an admin, or the person's own.
func (c *Chat) DefaultAccountFor(owner, accountOwner string) bool {
	if accountOwner == "" {
		return c.PooledAccounts(owner)
	}
	return strings.EqualFold(accountOwner, owner)
}

// ---- a person's own accounts (P1) ----
//
//	GET    /api/chat/my-accounts          the caller's own accounts
//	POST   /api/chat/my-accounts          {driver: "claude", label, token}
//	DELETE /api/chat/my-accounts/{id}
//
// Any person on the Papaya (admin or member), from a device that may
// approve. A Claude setup token only for now: an OpenRouter key is never
// taken here (a personal key would run on someone else's machine; Alex's
// default: refused until per-share capped keys exist).

func (s *Server) listMyAccounts(w http.ResponseWriter, r *http.Request) {
	f, ok := factsOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	if err != nil {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	out := []vault.Info{}
	if o := s.chat.opts.ProviderAccounts; o != nil && o.Vault != nil {
		for _, in := range o.Vault.List() {
			if in.Owner != "" && strings.EqualFold(in.Owner, caller.Login) {
				out = append(out, in)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) addMyAccount(w http.ResponseWriter, r *http.Request) {
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	o := s.chat.opts.ProviderAccounts
	if o == nil || o.Vault == nil {
		writeError(w, http.StatusNotFound, "accounts are not available on this hub")
		return
	}
	var req struct {
		Driver string `json:"driver"`
		Label  string `json:"label"`
		Token  string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, `expected {"driver":"claude","label":"My Claude","token":"sk-ant-oat01-…"}`)
		return
	}
	label := strings.TrimSpace(req.Label)
	tok := strings.TrimSpace(req.Token)
	switch {
	case req.Driver != agent.KindClaude:
		writeError(w, http.StatusBadRequest, "for now your own account is a Claude subscription (a setup token from `claude setup-token`)")
		return
	case label == "" || len(label) > 60 || strings.ContainsAny(label, "\r\n\t") || credentialShaped(label):
		writeError(w, http.StatusBadRequest, "the account needs a name of at most 60 characters (not a key or token)")
		return
	case strings.HasPrefix(tok, "sk-or-"):
		writeError(w, http.StatusBadRequest, "a personal OpenRouter key is not taken: it would run on other people's machines")
		return
	case !strings.HasPrefix(tok, claudeSetupTokenPrefix) || len(tok) < len(claudeSetupTokenPrefix)+8 || !runner.CredTokenValid([]byte(tok)):
		writeError(w, http.StatusBadRequest, "that does not look like a Claude setup token (expected sk-ant-oat01-…)")
		return
	}
	in, err := o.Vault.Enroll(f.login, vault.NewAccount{Owner: f.login, Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: label, APIKey: tok})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the token could not be stored; nothing was kept")
		return
	}
	s.chat.audit(r.Context(), f, "account.enroll.own", in.ID, 0)
	if s.chat.opts.Providers != nil {
		s.chat.BroadcastProviders(s.chat.opts.Providers.Snapshot())
	}
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) removeMyAccount(w http.ResponseWriter, r *http.Request) {
	f, ok := s.approver(w, r)
	if !ok {
		return
	}
	o := s.chat.opts.ProviderAccounts
	if o == nil || o.Vault == nil {
		writeError(w, http.StatusNotFound, "no such account")
		return
	}
	in, found := o.Vault.Get(r.PathValue("id"))
	if !found || in.Owner == "" || !strings.EqualFold(in.Owner, f.login) {
		writeError(w, http.StatusNotFound, "no such account")
		return
	}
	held, err := o.Vault.Remove(f.login, in.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not remove the account")
		return
	}
	if len(held) > 0 && o.Revoked != nil {
		o.Revoked(context.WithoutCancel(r.Context()), held)
	}
	s.chat.audit(r.Context(), f, "account.remove.own", in.ID, 0)
	if s.chat.opts.Providers != nil {
		s.chat.BroadcastProviders(s.chat.opts.Providers.Snapshot())
	}
	w.WriteHeader(http.StatusNoContent)
}
