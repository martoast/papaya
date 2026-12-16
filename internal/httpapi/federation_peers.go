package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/setup"
)

// The agents' side of linked Papayas (federation.go): list_agents shows the
// linked hubs' agents with their address, send_message reaches them by it
// (name@hub, or id@hub; never by a plain name, and only when no agent of
// this hub has the name), and wait_for_agent waits for the run the caller's
// own message started there. read_agent, interrupt_agent and start_chat
// never cross a link.

// errRemoteNoRead and errRemoteNoDrive refuse what never crosses a link.
var (
	errRemoteNoRead  = errors.New("an agent on a linked Papaya can be messaged, and waited on for the run your own message started, never read")
	errRemoteNoDrive = errors.New("an agent on a linked Papaya can only be messaged, never stopped or driven")
	errRemoteWait    = errors.New("for an agent on a linked Papaya, wait only with the runId your send_message to it returned")
)

// fedLinks are the links me's agent may use: every link when its owner is
// one of this hub's admins, only those the admin let reach the team when it
// is a member's. Nil when linked Papayas are off.
func (b peerBackend) fedLinks(me agent.Thread) (*federation, *setup.Store, []setup.Link) {
	f, st := b.s.federation(), b.s.store()
	if f == nil || st == nil || b.s.auth == nil || me.Owner == "" {
		return nil, nil, nil
	}
	admin := b.s.auth.IsAdmin(me.Owner)
	member := !admin && st.IsMember(me.Owner)
	var out []setup.Link
	for _, l := range st.Links() {
		if admin || (member && l.ReachTeam) {
			out = append(out, l)
		}
	}
	return f, st, out
}

// fedErr is a failed call to link l, in words for the calling agent.
func fedErr(l setup.Link, err error) error {
	var fe fedError
	if errors.As(err, &fe) {
		return fmt.Errorf("the linked Papaya %q answered: %s", l.Label, fe.msg)
	}
	return fmt.Errorf("the linked Papaya %q %v", l.Label, err)
}

// remoteSuffix splits name@hub when hub is one of the links me's agent may
// use: that link and the agent's name there.
func (b peerBackend) remoteSuffix(me agent.Thread, name string) (setup.Link, string, bool) {
	n := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "chat:"))
	if strings.HasPrefix(strings.ToLower(n), "tab:") {
		return setup.Link{}, "", false // a tab is never on a linked Papaya
	}
	i := strings.LastIndex(n, "@")
	if i <= 0 || i == len(n)-1 {
		return setup.Link{}, "", false
	}
	hub := strings.ToLower(strings.TrimSpace(n[i+1:]))
	_, _, links := b.fedLinks(me)
	for _, l := range links {
		if l.Label == hub {
			return l, strings.TrimSpace(n[:i]), true
		}
	}
	return setup.Link{}, "", false
}

// remoteList is each usable link's agents, asked of every linked hub at
// once and bounded by fedListTimeout; a hub that cannot be reached, or does
// not admit this one, is left out.
func (b peerBackend) remoteList(ctx context.Context, me agent.Thread) map[string][]fedAgent {
	f, st, links := b.fedLinks(me)
	if f == nil || len(links) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, fedListTimeout)
	defer cancel()
	out := map[string][]fedAgent{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, l := range links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			al, err := f.active(ctx, st, l.ID)
			if err != nil {
				log.Printf("federation: list over %q: %v", l.Label, err)
				return
			}
			var got fedAgents
			if err := f.do(ctx, st, al, http.MethodGet, fedPrefix+"agents", nil, &got); err != nil {
				log.Printf("federation: list over %q: %v", l.Label, err)
				return
			}
			var clean []fedAgent
			for _, a := range got.Agents {
				if len(clean) >= fedMaxAgents {
					break
				}
				id := a.ID
				if !fedToken(id) {
					id = ""
				}
				a := fedAgent{
					ID: id, Name: fedDisplay(a.Name, 100), Machine: fedDisplay(a.Machine, 100), State: fedDisplay(a.State, 20),
					Provider: fedDisplay(a.Provider, 40), Model: fedDisplay(a.Model, 80), Owner: fedDisplay(a.Owner, 200),
				}
				if a.Name != "" {
					clean = append(clean, a)
				}
			}
			mu.Lock()
			out[l.ID] = clean
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// remoteAgents is list_agents' part for the linked hubs. Each carries the
// address send_message takes for it: name@hub, or id@hub when another agent
// there has the same name.
func (b peerBackend) remoteAgents(ctx context.Context, me agent.Thread) []peers.Agent {
	_, _, links := b.fedLinks(me)
	lists := b.remoteList(ctx, me)
	var out []peers.Agent
	for _, l := range links {
		seen := map[string]int{}
		for _, a := range lists[l.ID] {
			seen[strings.ToLower(a.Name)]++
		}
		for _, a := range lists[l.ID] {
			addr := a.Name + "@" + l.Label
			if seen[strings.ToLower(a.Name)] > 1 && a.ID != "" {
				addr = a.ID + "@" + l.Label
			}
			out = append(out, peers.Agent{
				Name: a.Name, Kind: "chat", Machine: a.Machine, State: a.State, Provider: a.Provider, Model: a.Model,
				Owner: a.Owner, Remote: true, Hub: l.Label, ID: a.ID, Address: addr,
			})
		}
	}
	return out
}

// sendRemote sends text from me's agent to agent to on link l's hub. The
// message there is always a turn of its own or a queued one (never joined
// to a running turn), so the run it returns is the sender's to wait on.
func (b peerBackend) sendRemote(ctx context.Context, me agent.Thread, l setup.Link, to, text string) (peers.Delivery, error) {
	f, st, links := b.fedLinks(me)
	allowed := false
	for _, x := range links {
		allowed = allowed || x.ID == l.ID
	}
	if f == nil || !allowed {
		return peers.Delivery{}, noAgentError{fmt.Sprintf("no agent is called %q", to)}
	}
	if strings.TrimSpace(to) == "" {
		return peers.Delivery{}, errors.New("name the agent before @ (list_agents shows them)")
	}
	if !f.outMsg.allow(l.ID, time.Now()) {
		return peers.Delivery{}, fmt.Errorf("too many messages to the linked Papaya %q this minute; wait a little", l.Label)
	}
	hctx, hcancel := context.WithTimeout(ctx, fedHelloTimeout)
	al, err := f.active(hctx, st, l.ID)
	hcancel()
	if err != nil {
		return peers.Delivery{}, fedErr(l, err)
	}
	l = al
	// One clientId for every try of this message: the other hub keeps a
	// receipt per link and clientId, so a try whose answer was lost (the
	// message delivered there all the same) answers again with the run the
	// first one started instead of starting another.
	msg := fedMessage{
		From: fedFrom{Agent: peers.ThreadName(me), Machine: me.MachineName, Owner: me.Owner, ID: me.ID},
		To:   to, Text: text, Mode: agent.SendQueue, ClientID: randomToken(12),
	}
	var d fedDelivery
	for try := 1; ; try++ {
		d = fedDelivery{}
		err = f.do(ctx, st, l, http.MethodPost, fedPrefix+"messages", msg, &d)
		if err == nil || !errors.Is(err, errFedUnreachable) || try == fedSendTries || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		log.Printf("federation: message from %q (%s) to %q on %q failed: %v", peers.ThreadName(me), me.ID, fedDisplay(to, 100), l.Label, err)
		if errors.Is(err, errFedUnreachable) {
			return peers.Delivery{}, fmt.Errorf("the linked Papaya %q did not answer, so the message may or may not have arrived there; before sending it again, ask that agent whether it got it", l.Label)
		}
		return peers.Delivery{}, fedErr(l, err)
	}
	if !validRemoteRun(d.RunID) {
		return peers.Delivery{}, fmt.Errorf("the linked Papaya %q answered with no usable run", l.Label)
	}
	name := fedDisplay(d.To, 100)
	if name == "" {
		name = fedDisplay(to, 100)
	}
	delivery := d.Delivery
	if delivery != "started" && delivery != "queued" {
		delivery = "sent"
	}
	f.noteSent(l.ID, d.RunID, me.ID, name)
	log.Printf("federation: message from %q (%s, owner %q) to %q on %q, run %s, %d bytes", peers.ThreadName(me), me.ID, me.Owner, name, l.Label, d.RunID, len(text))
	return peers.Delivery{To: name + "@" + l.Label, Kind: "chat", RunID: d.RunID, Delivery: delivery}, nil
}

// fedSendTries is how many times one message is tried (with one clientId)
// when the other hub does not answer.
const fedSendTries = 2

// remoteRunStatuses are the run states another hub may report.
var remoteRunStatuses = map[string]bool{
	string(agent.RunQueued): true, string(agent.RunRunning): true, string(agent.RunCompleted): true,
	string(agent.RunFailed): true, string(agent.RunInterrupted): true, string(agent.RunCancelled): true,
}

// waitRemote is wait_for_agent for an agent on a linked hub: only for a run
// this very chat's message started there (recorded when it was sent, and
// always checked again by the other hub, which knows which agent's message
// started each run). handled is false when name and runID are not about a
// linked hub at all; a name an agent of this hub has is always this hub's.
func (b peerBackend) waitRemote(ctx context.Context, me agent.Thread, name, runID string, timeout time.Duration) (peers.WaitResult, bool, error) {
	f, st, links := b.fedLinks(me)
	if f == nil || len(links) == 0 {
		return peers.WaitResult{}, false, nil
	}
	sl, sname, suffixed := b.remoteSuffix(me, name)
	if suffixed {
		if sc, err := b.ownerScope(me); err == nil {
			if _, _, err := b.resolveMessage(ctx, me, sc, name); !isNoAgent(err) {
				return peers.WaitResult{}, false, nil // this hub's own
			}
		}
	}
	var l setup.Link
	var rec fedSent
	found := false
	if runID != "" {
		want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "chat:")))
		for _, x := range links {
			r, ok := f.sentBy(x.ID, runID, me.ID)
			if !ok || (suffixed && x.ID != sl.ID) {
				continue
			}
			to := strings.ToLower(r.to)
			if !suffixed && want != to && want != to+"@"+x.Label {
				continue
			}
			l, rec, found = x, r, true
			break
		}
	}
	if !found {
		if !suffixed {
			return peers.WaitResult{}, false, nil
		}
		if runID == "" || !validRemoteRun(runID) {
			return peers.WaitResult{}, true, errRemoteWait
		}
		// No record here (this hub restarted since the message was sent):
		// the other hub still answers only for a run this chat's own
		// message started, so it is asked.
		l, rec, found = sl, fedSent{to: sname}, true
	}
	display := rec.to + "@" + l.Label
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	path := fedPrefix + "runs/" + fedURLPath(runID) + "?from=" + url.QueryEscape(me.ID)
	var lastErr error
	for {
		cur, ok := st.Link(l.ID)
		if !ok {
			return peers.WaitResult{}, true, fmt.Errorf("the link to %q was removed", l.Label)
		}
		cctx, ccancel := context.WithTimeout(ctx, fedTimeout)
		var r fedRun
		err := f.do(cctx, st, cur, http.MethodGet, path, nil, &r)
		ccancel()
		switch {
		case err == nil && r.Ended:
			status := r.Status
			if !remoteRunStatuses[status] {
				status = "ended"
			}
			res := peers.WaitResult{Name: display, Status: status, Text: fedText(r.Text, fedMaxText)}
			if status == string(agent.RunCompleted) {
				res.StillWorking, res.Note = fedDisplay(r.StillWorking, 300), peers.TurnEndedNote
			}
			return res, true, nil
		case err == nil:
			lastErr = nil
		case errors.Is(err, errFedUnreachable), errors.Is(err, errFedBusy):
			lastErr = err // the hub may be back by the next try
		default:
			return peers.WaitResult{}, true, fedErr(cur, err)
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return peers.WaitResult{}, true, fedErr(cur, lastErr)
			}
			return peers.WaitResult{Name: display, Status: "working", TimedOut: true}, true, nil
		case <-time.After(fedPoll):
		}
	}
}
