package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/vault"
)

// enrichProviders upgrades a probed provider's state from sign_in to ready
// when the hub's vault holds a signed-in account for (driver, machine), and
// expands Claude into per-account entries (each hub Claude account plus
// "This machine") when the vault holds Claude accounts for that machine.
func (c *Chat) enrichProviders(list []providers.Provider) []providers.Provider {
	if len(list) == 0 {
		return list
	}
	var vlt *vault.Vault
	if o := c.opts.ProviderAccounts; o != nil {
		vlt = o.Vault
	}
	if vlt == nil {
		return list
	}
	out := make([]providers.Provider, 0, len(list)+4)
	for _, item := range list {
		if item.Driver == agent.KindClaude {
			accts := vlt.For(agent.KindClaude, item.Machine)
			if len(accts) > 0 {
				for _, a := range accts {
					cp := item
					cp.Account = agent.HubAccountPrefix + a.ID
					cp.Label = a.Label
					if a.Gateway == vault.GatewayOpenRouter {
						// Its models are OpenRouter's (chat_openrouter.go).
						cp.Models = c.openRouter.Models(func() {
							if c.opts.Providers != nil {
								c.BroadcastProviders(c.opts.Providers.Snapshot())
							}
						})
					}
					if a.State == vault.StateNeedsSignIn {
						cp.State = runner.ProbeSignIn
						cp.Message = "This account needs a new token"
					}
					out = append(out, cp)
				}
				continue
			}
		}
		p := item
		if p.State == runner.ProbeSignIn {
			for _, acct := range vlt.For(p.Driver, p.Machine) {
				if acct.State != vault.StateNeedsSignIn {
					p.State = runner.ProbeReady
					p.Message = ""
					break
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// providersJSON returns the current discovered providers as JSON for HelloFrame,
// or nil when discovery is not configured.
func (c *Chat) providersJSON(login string) json.RawMessage {
	if c == nil || c.opts.Providers == nil {
		return nil
	}
	snap := c.providersFor(c.enrichProviders(c.opts.Providers.Snapshot()), login)
	if len(snap) == 0 {
		return nil
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return nil
	}
	return b
}

// BroadcastProviders pushes a "providers" frame to all open /ws/chat sockets.
func (c *Chat) BroadcastProviders(list []providers.Provider) {
	if c == nil {
		return
	}
	snap := c.enrichProviders(list)
	c.sockMu.Lock()
	socks := make([]*chatSocket, 0, len(c.open))
	for k := range c.open {
		socks = append(socks, k)
	}
	c.sockMu.Unlock()
	frames := map[string]agent.ProvidersFrame{}
	for _, k := range socks {
		// Each person sees the hub's accounts (an admin) and their own,
		// never another person's (P1).
		login := k.facts.login
		frame, ok := frames[login]
		if !ok {
			b, err := json.Marshal(c.providersFor(snap, login))
			if err != nil {
				continue
			}
			frame = agent.ProvidersFrame{Type: agent.FrameProviders, Providers: b}
			frames[login] = frame
		}
		k.send(frame)
	}
}

// refreshProviders is POST /api/chat/providers/refresh, called when the user
// opens the model picker to request a debounced background probe.
func (s *Server) refreshProviders(w http.ResponseWriter, r *http.Request) {
	if s.chat != nil && s.chat.opts.Providers != nil {
		s.chat.opts.Providers.RequestRefresh()
	}
	// The picker opened: the hub accounts' usage is read again too (T3
	// Code refreshes limits as the menu opens), at most every 30 s per
	// account. Members do not see it, so it is not read for them.
	if f, ok := factsOf(r); ok && !f.member && s.chat != nil && s.chat.opts.UsagePoll != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.chat.ctx), time.Minute)
			defer cancel()
			s.chat.opts.UsagePoll(ctx, true)
		}()
	}
	w.WriteHeader(http.StatusNoContent)
}

// validateEffort checks cmd.Effort against the target model's reported efforts
// in the provider discovery cache. Returns an error message when the model is
// known with a non-empty effort list that does not include the requested value.
func (c *Chat) validateEffort(t agent.Thread, cmd agent.ClientCommand) string {
	if c == nil || c.opts.Providers == nil || cmd.Type != agent.CmdThreadSet || cmd.Effort == nil {
		return ""
	}
	eff := strings.TrimSpace(*cmd.Effort)
	if eff == "" {
		return ""
	}
	machine := c.MachineState(t.Machine).Name
	if machine == "" {
		machine = t.Machine
	}
	p, ok := c.opts.Providers.Cache().Get(machine, t.Agent)
	if !ok || len(p.Models) == 0 {
		return ""
	}
	targetModel := t.Model
	if cmd.Model != nil {
		targetModel = *cmd.Model
	}
	var matched *providers.Model
	for i := range p.Models {
		m := &p.Models[i]
		if targetModel != "" && targetModel != "default" {
			if m.ID == targetModel {
				matched = m
				break
			}
		} else if m.IsDefault {
			matched = m
			break
		}
	}
	if matched == nil || len(matched.Efforts) == 0 {
		return ""
	}
	if !slices.Contains(matched.Efforts, eff) {
		return fmt.Sprintf("effort %q is not supported by %s", eff, matched.ID)
	}
	return ""
}

// ChatAllowedMachines returns the configured machine names where chat is allowed.
func (c *Chat) ChatAllowedMachines() []string {
	s := c.srv.Load()
	if s == nil {
		return nil
	}
	allowed := s.chatAllowed()
	out := make([]string, 0, len(allowed))
	for name := range allowed {
		out = append(out, name)
	}
	return out
}

// DialConfiguredMachine dials a configured machine whose identity has already
// been verified, returning a checked TargetConn for probing without triggering
// quarantine on machines that have not finished initial verification yet.
func (c *Chat) DialConfiguredMachine(ctx context.Context, machine string) (*TargetConn, error) {
	s := c.srv.Load()
	if s == nil {
		return nil, errNoTargetDialer
	}
	st := s.store()
	if st == nil {
		return nil, fmt.Errorf("setup is not available")
	}
	m, found := configuredMachine(st.Get().Machines, machine)
	if !found {
		return nil, fmt.Errorf("%s is not a configured machine", machine)
	}
	rec, ok := s.recordedID(m.Name)
	if !ok && m.FQDN != "" {
		rec, ok = s.recordedID(m.FQDN)
	}
	if !ok || rec.Changed {
		return nil, fmt.Errorf("%s is not verified yet", m.Name)
	}
	user := s.sshUserFor(m.Name)
	if user == "" {
		return nil, fmt.Errorf("%s has no SSH account configured", m.Name)
	}
	return s.dialTarget(ctx, claimKey(rec), user)
}

// providersFor keeps of list what login may pick: entries of no hub account,
// the hub's own accounts for an admin, and login's own accounts.
func (c *Chat) providersFor(list []providers.Provider, login string) []providers.Provider {
	out := make([]providers.Provider, 0, len(list))
	for _, p := range list {
		if owner, hub, ok := c.accountOwner(p.Account); hub {
			if !ok || !c.DefaultAccountFor(login, owner) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}
