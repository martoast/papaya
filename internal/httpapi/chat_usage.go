package httpapi

// Usage limits of the accounts the agents run on (internal/usage; the way
// T3 Code shows them). The hub keeps one reading per account: polled for
// hub accounts, merged from the agents' own streams while they work, and the
// machine probe's for a machine's own sign-in. Admins get it in their hello
// (Capabilities.Usage) and in a "usage" frame on every change; the model
// picker, the composer and the Accounts panel show it. The hub's accounts
// are the admin's, so members get none of it.
//
//	GET  /api/chat/usage           -> {usage: {key: limits}}
//	POST /api/chat/usage/refresh   read the hub accounts again now (throttled)

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/usage"
)

// usageDebounce gathers a burst of changes (a poll of every account) into
// one frame.
const usageDebounce = 300 * time.Millisecond

// usageJSON is every account's limits for the page, or nil.
func (c *Chat) usageJSON() json.RawMessage {
	if c == nil || c.opts.Usage == nil {
		return nil
	}
	b, err := json.Marshal(c.opts.Usage.All())
	if err != nil {
		return nil
	}
	return b
}

// UsageKey is the usage store key of the account t runs on (t.Account is
// the account in effect: a hub account, or "" for the machine's sign-in).
func (c *Chat) UsageKey(t agent.Thread) string {
	if id, ok := agent.HubAccountID(t.Account); ok {
		return usage.HubKey(id)
	}
	return usage.MachineKey(c.MachineState(t.Machine).Name, t.Agent)
}

// OnUsage takes the windows an agent reported (threads.Config.OnUsage).
func (c *Chat) OnUsage(t agent.Thread, ws []usage.Window) {
	if c == nil || c.opts.Usage == nil {
		return
	}
	c.opts.Usage.Update(c.UsageKey(t), ws, c.now().UnixMilli())
}

// usagePending is set while a broadcast is scheduled.
var usagePending atomic.Bool

// UsageChanged schedules a "usage" frame to every admin's page (the
// store's onChange).
func (c *Chat) UsageChanged() {
	if c == nil || !usagePending.CompareAndSwap(false, true) {
		return
	}
	time.AfterFunc(usageDebounce, func() {
		usagePending.Store(false)
		c.broadcastUsage()
	})
}

func (c *Chat) broadcastUsage() {
	b := c.usageJSON()
	if b == nil {
		return
	}
	frame := agent.UsageFrame{Type: agent.FrameUsage, Usage: b}
	c.sockMu.Lock()
	socks := make([]*chatSocket, 0, len(c.open))
	for k := range c.open {
		if !k.facts.member {
			socks = append(socks, k)
		}
	}
	c.sockMu.Unlock()
	for _, k := range socks {
		k.send(frame)
	}
}

func (s *Server) getUsage(w http.ResponseWriter, r *http.Request) {
	b := s.chat.usageJSON()
	if b == nil {
		b = json.RawMessage(`{}`)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]json.RawMessage{"usage": b})
}

// refreshUsage reads the hub accounts again, in the background; the result
// arrives as a "usage" frame.
func (s *Server) refreshUsage(w http.ResponseWriter, r *http.Request) {
	if p := s.chat.opts.UsagePoll; p != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.chat.ctx), time.Minute)
			defer cancel()
			p(ctx, true)
		}()
	}
	w.WriteHeader(http.StatusNoContent)
}
