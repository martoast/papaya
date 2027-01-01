package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/internal/version"
)

// Agent-to-agent messaging, the hub's end (internal/peers is the MCP layer).
// Every call acts for the calling thread's OWNER, under the same rules as the
// owner's own chats and tabs (chatSees, sessionsFor), as an agent caller
// (agent.Caller.AgentOf): it can never approve a request, never raise a
// thread above the sender's mode. Papaya puts no count or rate limit on agents
// messaging each other (Alex, 2026-12-07).

// HandleMCP answers the Papaya MCP tools for the agent of thread t
// (threads.MCPHandler).
func (c *Chat) HandleMCP(ctx context.Context, t agent.Thread, payload json.RawMessage) json.RawMessage {
	s := c.srv.Load()
	if s == nil {
		return (&peers.Server{B: offBackend{}, Version: version.Version}).Handle(ctx, t, payload)
	}
	out := (&peers.Server{B: peerBackend{s: s}, Version: version.Version}).Handle(ctx, t, payload)
	// What a Conductor did goes in its owner's activity feed (chat_activity.go).
	c.noteConductorCall(ctx, s, t, payload, out)
	return out
}

// mcpGuardKey carries, through one tool call, what an answer's handoff
// must check again (HandleMCPGuarded).
type mcpGuardKey struct{}

// mcpGuardInfo is filled by a tool whose answer holds data that may only
// leave while its caller may still see it (view_shared).
type mcpGuardInfo struct {
	set    bool
	owner  string
	policy int64
	source string // the asking Conductor
	target string // the chat whose data the answer holds
}

// HandleMCPGuarded is HandleMCP with a handoff check for answers that hold
// another chat's data (threads.MCPGuardedHandler; Sol,
// conductor-plus-97e9617 3): under the gate's read side, held through the
// runner write, the policy version is the one the data was read under, the
// asking Conductor is still its owner's live Conductor on a machine they
// may use, and the chat the data came from is still theirs to see.
func (c *Chat) HandleMCPGuarded(ctx context.Context, t agent.Thread, payload json.RawMessage) (json.RawMessage, func() (func(), bool)) {
	info := &mcpGuardInfo{}
	out := c.HandleMCP(context.WithValue(ctx, mcpGuardKey{}, info), t, payload)
	if !info.set {
		return out, nil
	}
	s := c.srv.Load()
	return out, func() (func(), bool) {
		if s == nil {
			return nil, false
		}
		c.readGate(info.owner)
		if c.handoffAllowed(ctx, s, info) {
			return c.gate.RUnlock, true
		}
		c.gate.RUnlock()
		return nil, false
	}
}

// handoffAllowed is the check HandleMCPGuarded makes at handoff. The caller
// holds the gate's read side; only recorded state is read.
func (c *Chat) handoffAllowed(ctx context.Context, s *Server, info *mcpGuardInfo) bool {
	if v, err := c.opts.Store.PolicyVersion(ctx); err != nil || v != info.policy {
		return false
	}
	b := peerBackend{s: s}
	sc, err := b.scopeOfOwner(info.owner)
	if err != nil {
		return false
	}
	src, err := c.opts.Store.GetThread(ctx, info.source)
	if err != nil || !src.Conductor || src.Owner != info.owner || src.ArchivedAt != 0 || src.DeletingAt != 0 || !s.chatSees(sc, src) {
		return false
	}
	tg, err := c.opts.Store.GetThread(ctx, info.target)
	return err == nil && tg.Owner == info.owner && tg.DeletingAt == 0 && s.chatSees(sc, tg)
}

type offBackend struct{}

var errPeersOff = errors.New("chat is not ready on this Papaya hub yet")

func (offBackend) List(context.Context, agent.Thread) ([]peers.Agent, error) { return nil, errPeersOff }
func (offBackend) Read(context.Context, agent.Thread, string, int) (string, error) {
	return "", errPeersOff
}
func (offBackend) Send(context.Context, agent.Thread, string, string, string) (peers.Delivery, error) {
	return peers.Delivery{}, errPeersOff
}
func (offBackend) Wait(context.Context, agent.Thread, string, string, time.Duration) (peers.WaitResult, error) {
	return peers.WaitResult{}, errPeersOff
}
func (offBackend) Start(context.Context, agent.Thread, peers.StartRequest) (peers.Delivery, error) {
	return peers.Delivery{}, errPeersOff
}
func (offBackend) Interrupt(context.Context, agent.Thread, string) error { return errPeersOff }
func (offBackend) Share(context.Context, agent.Thread, string, string) (peers.ShareResult, error) {
	return peers.ShareResult{}, errPeersOff
}

type peerBackend struct{ s *Server }

// ownerScope is the terminal and chat scope of the calling thread's owner.
func (b peerBackend) ownerScope(me agent.Thread) (scope, error) {
	sc, err := b.scopeOfOwner(me.Owner)
	// Agent messaging stays inside one owner (docs/chat/12 T5): an agent,
	// the Conductor included, lists, reads, messages and watches only its
	// owner's own chats and tabs, never a teammate's, even an admin's agent.
	sc.ownOnly = true
	sc.project = me.ProjectID
	return sc, err
}

// errOwnerGone: the chat's owner is neither an admin nor on the team now.
var errOwnerGone = errors.New("this chat's owner is no longer on the team")

// scopeOfOwner is the terminal and chat scope of owner, read fresh.
func (b peerBackend) scopeOfOwner(owner string) (scope, error) {
	if owner == "" {
		return scope{}, errors.New("this chat has no owner")
	}
	sc := scope{user: owner}
	// Read first: a policy change after it fences everything done in this
	// scope (the manager's commit compares it, 12 T7).
	if c := b.s.chat; c != nil {
		v, err := c.opts.Store.PolicyVersion(context.Background())
		if err != nil {
			return scope{}, errors.New("could not check this chat's access; retry")
		}
		sc.policy = v
	}
	st := b.s.store()
	switch {
	case st != nil && st.IsMember(owner):
		sc.member = true
		sc.machines = st.MemberMachines(owner)
	case b.s.auth != nil && !b.s.auth.IsAdmin(owner):
		// Removed from the team since the chat started: its agents lose
		// every tool at once (docs/chat/09-teams.md 9.2), and are never
		// taken for an admin's.
		return scope{}, errOwnerGone
	}
	return sc, nil
}

// agentCaller is the calling thread as a caller of the thread manager, with
// mode the mode its calling run executes at (sourceMode).
func agentCaller(me agent.Thread, sc scope, mode string) agent.Caller {
	return agent.Caller{
		Login: me.Owner, Admin: !sc.member, AgentOf: me.ID, Policy: sc.policy,
		AgentName: peers.ThreadName(me), AgentMachine: me.MachineName, AgentMode: mode,
		AgentConductor: me.Conductor, AgentProjectLead: leadOf(me),
	}
}

// leadOf is the project me leads, or "".
func leadOf(me agent.Thread) string {
	if me.ProjectLead {
		return me.ProjectID
	}
	return ""
}

// sourceMode is the mode the calling thread's active run executes at (its
// ceiling caps the thread's setting), the most it may lend; supervised when
// it has no readable active run (Sol on agent-steer 9a55761).
func (b peerBackend) sourceMode(ctx context.Context, me agent.Thread) string {
	m := b.s.chat.opts.Manager
	if m == nil {
		return agent.ModeSupervised
	}
	// Asked of the source's actor now, not of the copy of the thread the
	// call came with: the current setting, for the run the call came from
	// only (a delayed call from an earlier run gets supervised).
	return m.CallerMode(ctx, me.ID, me.ActiveRunID)
}

// target is one resolved name.
type target struct {
	chat *agent.Thread
	tab  *hub.Session
}

func (b peerBackend) chats(ctx context.Context, sc scope) ([]agent.Thread, error) {
	st := b.s.chat.opts.Store
	ts, err := st.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		return nil, err
	}
	out := ts[:0]
	for _, t := range ts {
		if t.ArchivedAt != 0 || t.DeletingAt != 0 || !b.s.chatSees(sc, t) || (sc.ownOnly && t.Owner != sc.user) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// tabs are the owner's terminal tabs, except the one a chat itself opened
// (its linked terminal), which is not another agent.
func (b peerBackend) tabs(sc scope) []*hub.Session {
	if b.s.hub == nil { // a chat-only server (tests): no terminals
		return nil
	}
	all := b.s.sessionsFor(sc)
	out := all[:0]
	for _, sess := range all {
		if sess.View().Thread != "" || (sc.ownOnly && sess.Owner != sc.user) {
			continue
		}
		out = append(out, sess)
	}
	return out
}

// resolve finds one agent by its exact name: a chat's name (or title, or id)
// or a tab's label or tmux workspace, without case; "chat:" or "tab:" forces
// the kind; anything ambiguous or partial is refused, never guessed.
func (b peerBackend) resolve(ctx context.Context, sc scope, name string) (target, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	kind := ""
	if k, rest, ok := strings.Cut(want, ":"); ok && (k == "chat" || k == "tab") {
		kind, want = k, strings.TrimSpace(rest)
	}
	want = strings.TrimPrefix(want, "papaya-")
	if want == "" {
		return target{}, errors.New("name an agent (list_agents shows them)")
	}
	var exact, prefix []cand
	add := func(labels []string, t target, display string) {
		for _, l := range labels {
			l = strings.ToLower(strings.TrimSpace(l))
			if l == "" {
				continue
			}
			if l == want {
				exact = append(exact, cand{display, t})
				return
			}
		}
		for _, l := range labels {
			l = strings.ToLower(strings.TrimSpace(l))
			if l != "" && strings.HasPrefix(l, want) {
				prefix = append(prefix, cand{display, t})
				return
			}
		}
	}
	if kind != "tab" {
		cs, err := b.chats(ctx, sc)
		if err != nil {
			return target{}, err
		}
		for i := range cs {
			t := cs[i]
			add([]string{t.Name, t.Title, t.ID}, target{chat: &t}, "chat "+peers.ThreadName(t))
		}
	}
	if kind != "chat" {
		for _, sess := range b.tabs(sc) {
			v := sess.View()
			add([]string{v.Name, strings.TrimPrefix(v.Workspace, "papaya-")}, target{tab: sess}, "tab "+v.Name)
		}
	}
	pick := func(cs []cand) (target, error) {
		if len(cs) == 1 {
			return cs[0].t, nil
		}
		names := make([]string, 0, len(cs))
		for _, c := range cs {
			names = append(names, c.label)
		}
		sort.Strings(names)
		return target{}, fmt.Errorf("%q could mean %s; use the full name, or put chat: or tab: before it", name, strings.Join(names, ", "))
	}
	if len(exact) > 1 && sc.project != "" {
		// Chats of the same name in several projects: the caller's own
		// project's comes first (Alex: same names in different projects
		// must not get each other's messages).
		var mine []cand
		for _, c := range exact {
			if c.t.chat != nil && c.t.chat.ProjectID == sc.project {
				mine = append(mine, c)
			}
		}
		if len(mine) == 1 {
			return mine[0].t, nil
		}
	}
	if len(exact) > 1 {
		b.labelProjects(ctx, sc.user, exact)
	}
	if len(exact) > 0 {
		return pick(exact)
	}
	// No prefix guessing: an agent's message delivered to the wrong agent
	// is worse than one not delivered (a reply to "Henry" once reached
	// "henry2-switch-probe"). Close names are offered instead.
	if len(prefix) > 0 {
		names := make([]string, 0, len(prefix))
		for _, c := range prefix {
			names = append(names, c.label)
		}
		sort.Strings(names)
		if len(names) > 5 {
			names = names[:5]
		}
		return target{}, fmt.Errorf("no chat or tab is called exactly %q; did you mean %s? Use the full name", name, strings.Join(names, ", "))
	}
	return target{}, noAgentError{fmt.Sprintf("no chat or tab is called %q (list_agents shows them)", name)}
}

// noAgentError: no agent of the caller's own has that name (a teammate's
// may: resolveTeam).
type noAgentError struct{ msg string }

func (e noAgentError) Error() string { return e.msg }

// isNoAgent reports whether err says no agent has the name asked for.
func isNoAgent(err error) bool {
	var na noAgentError
	return errors.As(err, &na)
}

// onTeam reports whether login is on this Papaya's team: an admin or a
// member.
func (b peerBackend) onTeam(login string) bool {
	if login == "" {
		return false
	}
	if st := b.s.store(); st != nil && st.IsMember(login) {
		return true
	}
	return b.s.auth == nil || b.s.auth.IsAdmin(login)
}

// teamChats are the chats of me's teammates (Alex, 2026-12-14: every agent
// on the team may message every other): other owners on the team, never
// me's own (ownerScope has those).
func (b peerBackend) teamChats(ctx context.Context, me agent.Thread) ([]agent.Thread, error) {
	if !b.onTeam(me.Owner) {
		return nil, nil
	}
	ts, err := b.s.chat.opts.Store.ListThreads(ctx, store.ThreadFilter{IncludeSettled: true})
	if err != nil {
		return nil, err
	}
	var out []agent.Thread
	for _, t := range ts {
		if t.Owner == me.Owner || t.ArchivedAt != 0 || t.DeletingAt != 0 || !b.onTeam(t.Owner) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// resolveTeam finds a teammate's chat by its exact name, title or id; a name
// two teammates share is told apart as "name@owner" (the owner's login, or
// the part before its "@").
func (b peerBackend) resolveTeam(ctx context.Context, me agent.Thread, name string) (*agent.Thread, error) {
	want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "chat:")))
	owner := ""
	if n, o, ok := strings.Cut(want, "@"); ok {
		want, owner = strings.TrimSpace(n), strings.TrimSpace(o)
	}
	cs, err := b.teamChats(ctx, me)
	if err != nil {
		return nil, err
	}
	var hits []agent.Thread
	for _, t := range cs {
		if owner != "" {
			lo := strings.ToLower(t.Owner)
			local, _, _ := strings.Cut(lo, "@")
			if owner != lo && owner != local {
				continue
			}
		}
		for _, l := range []string{t.Name, t.Title, t.ID} {
			if l != "" && strings.ToLower(strings.TrimSpace(l)) == want {
				hits = append(hits, t)
				break
			}
		}
	}
	switch len(hits) {
	case 0:
		return nil, noAgentError{fmt.Sprintf("no chat or tab is called %q, yours or a teammate's (list_agents shows them)", name)}
	case 1:
		return &hits[0], nil
	}
	var names []string
	for _, t := range hits {
		local, _, _ := strings.Cut(t.Owner, "@")
		names = append(names, peers.ThreadName(t)+"@"+local)
	}
	sort.Strings(names)
	return nil, fmt.Errorf("%q could mean %s; name it with its owner", name, strings.Join(names, ", "))
}

// resolveMessage resolves a send_message or wait_for_agent target: the
// caller's own agents first; a name none of them has, a teammate's chat
// (teammate is then true).
func (b peerBackend) resolveMessage(ctx context.Context, me agent.Thread, sc scope, name string) (target, bool, error) {
	tg, err := b.resolve(ctx, sc, name)
	var na noAgentError
	if err == nil || !errors.As(err, &na) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "tab:") {
		return tg, false, err
	}
	t, terr := b.resolveTeam(ctx, me, name)
	if terr != nil {
		return target{}, false, terr
	}
	return target{chat: t}, true, nil
}

func chatState(t agent.Thread) string {
	switch {
	case t.PendingRequestID != "":
		return "needs-you"
	case t.ActiveRunID != "" || t.Status == agent.ThreadRunning || t.Status == agent.ThreadStarting:
		return "working"
	case t.Status == agent.ThreadFailed || t.Status == agent.ThreadLimited:
		return string(t.Status)
	}
	return "idle"
}

func tabState(sess *hub.Session) string {
	if as, _ := sess.AgentStatus(); as != "" {
		return as
	}
	return string(sess.View().State)
}

func (b peerBackend) List(ctx context.Context, me agent.Thread) ([]peers.Agent, error) {
	sc, err := b.ownerScope(me)
	if err != nil {
		return nil, err
	}
	cs, err := b.chats(ctx, sc)
	if err != nil {
		return nil, err
	}
	projectNames := b.projectNames(ctx, me.Owner)
	var out []peers.Agent
	for _, t := range cs {
		a := peers.Agent{Name: peers.ThreadName(t), Kind: "chat", Machine: t.MachineName, State: chatState(t), Provider: t.Agent, Model: t.Model, Self: t.ID == me.ID}
		if t.ProjectID != "" {
			a.Project = projectNames[t.ProjectID]
			a.SameProject = t.ProjectID == me.ProjectID
		}
		if t.Owner != me.Owner {
			a.Owner = t.Owner
		}
		out = append(out, a)
	}
	for _, sess := range b.tabs(sc) {
		v := sess.View()
		a := peers.Agent{Name: v.Name, Kind: "tab", Machine: v.Host, State: tabState(sess)}
		if o := sess.Owner; o != me.Owner {
			a.Owner = o
		}
		out = append(out, a)
	}
	// Teammates' chats: messageable, marked with whose they are.
	if tcs, err := b.teamChats(ctx, me); err == nil {
		for _, t := range tcs {
			out = append(out, peers.Agent{Name: peers.ThreadName(t), Kind: "chat", Machine: t.MachineName, State: chatState(t), Provider: t.Agent, Model: t.Model, Owner: t.Owner, Teammate: true})
		}
	}
	// Linked Papayas' agents: messageable, marked remote with their hub.
	out = append(out, b.remoteAgents(ctx, me)...)
	return out, nil
}

func (b peerBackend) Read(ctx context.Context, me agent.Thread, name string, lines int) (string, error) {
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, name)
	if err != nil {
		// A name no agent of this hub has may be one on a linked Papaya
		// (name@hub): never read across a link. A local name always wins.
		if _, _, ok := b.remoteSuffix(me, name); ok && isNoAgent(err) {
			return "", errRemoteNoRead
		}
		return "", err
	}
	if tg.tab != nil {
		out, err := tg.tab.Screen(ctx, lines)
		if errors.Is(err, hub.ErrNoWorkspace) {
			return "", err
		}
		if err != nil {
			return "", errors.New("could not reach that tab's machine")
		}
		return out, nil
	}
	return b.chatText(ctx, tg.chat.ID, lines, "")
}

// chatText renders a chat's last n messages as text: who said what. runID,
// when set, keeps only that run's messages.
func (b peerBackend) chatText(ctx context.Context, threadID string, n int, runID string) (string, error) {
	snap, err := b.s.chat.opts.Store.Snapshot(ctx, threadID, max(n*4, 50))
	if err != nil {
		return "", err
	}
	var parts []string
	for _, it := range snap.Items {
		if runID != "" && it.RunID != runID {
			continue
		}
		switch it.Type {
		case agent.ItemUserMessage:
			var um agent.UserMessage
			if json.Unmarshal(it.Payload, &um) == nil {
				who := "person"
				if um.Sender.Kind == agent.OriginAgent {
					who = "agent " + um.Sender.Name
				}
				parts = append(parts, "["+who+"] "+um.Text)
			}
		case agent.ItemAssistantMessage:
			var am agent.AssistantMessage
			if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
				parts = append(parts, "[assistant] "+am.Text)
			}
		}
	}
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	if len(parts) == 0 {
		return "(no messages yet)", nil
	}
	return strings.Join(parts, "\n\n"), nil
}

// lastAnswer is the last assistant text of a run.
func (b peerBackend) lastAnswer(ctx context.Context, threadID, runID string) string {
	snap, err := b.s.chat.opts.Store.Snapshot(ctx, threadID, 200)
	if err != nil {
		return ""
	}
	ans := ""
	for _, it := range snap.Items {
		if it.Type != agent.ItemAssistantMessage || (runID != "" && it.RunID != runID) {
			continue
		}
		var am agent.AssistantMessage
		if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
			ans = am.Text
		}
	}
	return ans
}

func clientID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "peer-" + hex.EncodeToString(b[:])
}

func (b peerBackend) Send(ctx context.Context, me agent.Thread, to, text, mode string) (peers.Delivery, error) {
	sc, err := b.ownerScope(me)
	if err != nil {
		return peers.Delivery{}, err
	}
	tg, teammate, err := b.resolveMessage(ctx, me, sc, to)
	if isNoAgent(err) {
		// No agent of this hub has the name. Only name@hub, with a hub this
		// agent may use, leaves this Papaya: a plain name never does, so a
		// typo or a renamed chat never sends a word to another person's hub.
		if l, name, ok := b.remoteSuffix(me, to); ok {
			return b.sendRemote(ctx, me, l, name, text)
		}
		if _, _, links := b.fedLinks(me); len(links) > 0 {
			return peers.Delivery{}, noAgentError{err.Error() + "; an agent on a linked Papaya is written with its hub, as its address in list_agents shows (name@hub)"}
		}
	}
	if err != nil {
		return peers.Delivery{}, err
	}
	if teammate {
		// A teammate's chat: the message, and only it, crosses owners.
		caller := agentCaller(me, sc, b.sourceMode(ctx, me))
		caller.TeamMessage = true
		return b.deliver(ctx, caller, tg, text, mode)
	}
	if tg.tab != nil {
		// Typing into a tab runs on the person's authority of the calling
		// turn: held, on that exact still-active run, for the whole paste
		// (no agent's message joins it meanwhile).
		release, ok := b.holdPersonTurn(ctx, me)
		if !ok {
			return peers.Delivery{}, errTurnNoTab
		}
		defer release()
	}
	return b.deliver(ctx, agentCaller(me, sc, b.sourceMode(ctx, me)), tg, text, mode)
}

// errTurnNoTab refuses typing into a terminal from a turn no person
// started: what is typed there runs in a shell, with no Papaya check
// between. A turn a person typed or spoke on a call may (Alex, 2026-12-06:
// spoken requests type into terminals too; Sol's review had blocked voice);
// one another agent started (which may itself come from a call, any number
// of hops back) or one the agent began by itself may not. Chats are still
// reachable; the thread manager limits what reaches them.
var errTurnNoTab = errors.New("only a turn a person started (typed or spoken on a call) can type into terminal tabs, not one started by another agent; send it to a chat instead")

// conductorMayStartFor: any chat but a Conductor may start chats; a Conductor
// only in a turn the person started (typed or spoken), never on its own after
// an agent's report or a notice. Unreadable turn: refused (fail closed).
func conductorMayStartFor(me agent.Thread, getRun func(id string) (agent.Run, error)) bool {
	return !me.Conductor || !tabTypingBlockedFor(me, getRun)
}

// errConductorAsk refuses a new chat the Conductor starts on its own (after
// an agent's report or a notice): it proposes one and the person says yes.
var errConductorAsk = errors.New("the Conductor starts a new chat only in a turn the person started: propose it (machine, agent, model, what it is for) and ask them")

// tabTypingBlocked reports whether me's current turn may not type into a
// terminal tab. When the turn cannot be read it says blocked (fail closed).
// holdPersonTurn holds the person's authority of me's active run for a
// privileged action (threads.Manager.HoldPersonTurn): only a run a person
// started, still active, that no agent's message joined.
func (b peerBackend) holdPersonTurn(ctx context.Context, me agent.Thread) (func(), bool) {
	release, _, ok := b.holdPersonTurnMode(ctx, me)
	return release, ok
}

// holdPersonTurnMode is holdPersonTurn with the mode the held run executes at.
func (b peerBackend) holdPersonTurnMode(ctx context.Context, me agent.Thread) (func(), string, bool) {
	if tabTypingBlockedFor(me, func(id string) (agent.Run, error) { return b.s.chat.opts.Store.GetRun(ctx, id) }) {
		return nil, "", false
	}
	m := b.s.chat.opts.Manager
	if m == nil {
		return nil, "", false
	}
	return m.HoldPersonTurnMode(ctx, me.ID, me.ActiveRunID)
}

func tabTypingBlockedFor(me agent.Thread, getRun func(id string) (agent.Run, error)) bool {
	if me.ActiveRunID == "" {
		return true
	}
	run, err := getRun(me.ActiveRunID)
	return err != nil || (run.Origin != agent.OriginHuman && run.Origin != agent.OriginVoice)
}

// deliver sends text to tg as caller (an agent caller).
func (b peerBackend) deliver(ctx context.Context, caller agent.Caller, tg target, text, mode string) (peers.Delivery, error) {
	d, _, err := b.deliverID(ctx, caller, tg, text, mode, clientID())
	return d, err
}

// deliverID is deliver with the send's client id (its receipt key) given,
// also answering the manager's refusal code ("" when accepted or when it
// went to a tab).
func (b peerBackend) deliverID(ctx context.Context, caller agent.Caller, tg target, text, mode, cid string) (peers.Delivery, string, error) {
	if tg.tab != nil {
		v := tg.tab.View()
		signed := caller.AgentName + " here: " + text
		if err := tg.tab.Say(ctx, signed, true, false); err != nil {
			if errors.Is(err, hub.ErrNoWorkspace) || errors.Is(err, hub.ErrDraftPending) {
				return peers.Delivery{}, "", err
			}
			return peers.Delivery{}, "", errors.New("could not reach that tab's machine")
		}
		b.s.events.publish(caller.Login, map[string]any{"type": "say", "from": caller.AgentName, "to": v.Name})
		return peers.Delivery{To: v.Name, Kind: "tab", Delivery: "pasted"}, "", nil
	}
	t := *tg.chat
	if t.ID == caller.AgentOf {
		return peers.Delivery{}, "", errors.New("that is this chat itself")
	}
	// A message to a working agent joins its running turn (auto, the
	// default), so the agent reads it now rather than after it finished
	// (Alex, 2026-12-08); queue waits for the turn to end. A turn an agent's
	// message joined loses the person's authority it had (typing into
	// terminal tabs, the Conductor's start_chat: Manager.HoldPersonTurn), and the
	// thread manager joins it only if the turn runs no higher than the
	// sender may; otherwise the message queues.
	wasActive := t.ActiveRunID != ""
	sendMode := mode
	if sendMode == agent.SendAuto || sendMode == "" {
		sendMode = agent.SendSteer
	}
	ack := b.s.chat.opts.Manager.Do(ctx, caller, agent.ClientCommand{
		Type: agent.CmdMessageSend, ClientID: cid, ThreadID: t.ID, Text: text, Mode: sendMode,
	})
	if !ack.OK {
		msg := "the message was not accepted"
		if ack.Error != "" {
			msg = ack.Error
		}
		return peers.Delivery{}, ack.Code, errors.New(msg)
	}
	d := peers.Delivery{To: peers.ThreadName(t), Kind: "chat", RunID: ack.RunID, Delivery: "started"}
	switch {
	case sendMode == agent.SendSteer && wasActive && ack.RunID == t.ActiveRunID:
		d.Delivery = "steered" // joined the running turn: the agent reads it now
	case ack.Interrupting:
		d.Delivery = "interrupting" // its turn was stopped: the message runs next
	case wasActive || mode == agent.SendQueue:
		d.Delivery = "queued"
	}
	return d, "", nil
}

func runEnded(st agent.RunStatus) bool {
	switch st {
	case agent.RunCompleted, agent.RunFailed, agent.RunInterrupted, agent.RunCancelled:
		return true
	}
	return false
}

// stillWorking says what the chat's agent is still doing after its run
// runID ended, in a few words, or "" when the hub sees nothing it can
// attribute to the agent itself: a turn the agent began by itself (origin
// self, after runID) running now, or background tasks still running (Claude
// reports them). A run someone else started (a person, another agent) is
// not the agent still working on this task, and is never counted.
func (b peerBackend) stillWorking(ctx context.Context, threadID, runID string) string {
	st := b.s.chat.opts.Store
	if t, err := st.GetThread(ctx, threadID); err == nil && t.ActiveRunID != "" && t.ActiveRunID != runID {
		if r, err := st.GetRun(ctx, t.ActiveRunID); err == nil && r.Origin == agent.OriginSelf {
			return "it has started a turn of its own and is working now"
		}
	}
	if m := b.s.chat.opts.Manager; m != nil && m.BackgroundWork(threadID) {
		return "it still has background work running and will carry on by itself when that finishes"
	}
	return ""
}

// Wait waits for the agent, then checks again that the caller may still see
// it before handing over what it wrote: a wait can last ten minutes, and
// access can be taken away meanwhile.
func (b peerBackend) Wait(ctx context.Context, me agent.Thread, name, runID string, timeout time.Duration) (peers.WaitResult, error) {
	if _, err := b.ownerScope(me); err != nil {
		return peers.WaitResult{}, err
	}
	if res, handled, err := b.waitRemote(ctx, me, name, runID, timeout); handled {
		return res, err
	}
	res, id, err := b.wait(ctx, me, name, runID, timeout)
	if err != nil {
		return res, err
	}
	bg := context.WithoutCancel(ctx)
	cur, err := b.s.chat.opts.Store.GetThread(bg, me.ID)
	if err != nil || cur.Owner != me.Owner || cur.DeletingAt != 0 {
		return peers.WaitResult{}, errors.New("this chat can no longer wait for that agent")
	}
	sc, err := b.ownerScope(cur)
	if err != nil {
		return peers.WaitResult{}, err
	}
	tg, _, err := b.resolveMessage(bg, cur, sc, name)
	switch {
	case err != nil:
		return peers.WaitResult{}, errors.New("that agent is no longer yours to see")
	case tg.tab != nil && tg.tab.ID != id, tg.chat != nil && tg.chat.ID != id:
		return peers.WaitResult{}, errors.New("that name now means another agent; wait again")
	}
	return res, nil
}

// wait does Wait's waiting; id is the chat's or tab's id it waited on.
func (b peerBackend) wait(ctx context.Context, me agent.Thread, name, runID string, timeout time.Duration) (peers.WaitResult, string, error) {
	sc, err := b.ownerScope(me)
	if err != nil {
		return peers.WaitResult{}, "", err
	}
	tg, teammate, err := b.resolveMessage(ctx, me, sc, name)
	if err != nil {
		return peers.WaitResult{}, "", err
	}
	if teammate {
		// A teammate's chat: waited on only for the run this chat's own
		// message started, so its answer to that message is all it reads.
		if runID == "" || !b.sentRun(ctx, tg.chat.ID, runID, me.ID) {
			return peers.WaitResult{}, "", errors.New("for a teammate's agent, wait only with the runId your send_message to it returned")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	st := b.s.chat.opts.Store
	// Claude can hold input until this tool returns. Leave the target running.
	yield := func() bool { m := b.s.chat.opts.Manager; return m != nil && m.HumanInputPending(me.ID) }
	waiting := peers.WaitResult{Name: name, Status: "working", Note: "Your person sent a follow-up. Read it now. The other agent is still working."}
	if tg.tab != nil {
		sess := tg.tab
		v := sess.View()
		// A tab is done when its program says it is no longer working.
		for {
			if s := tabState(sess); s != "working" {
				out, _ := sess.Screen(ctx, peers.DefaultLines)
				return peers.WaitResult{Name: v.Name, Status: s, Text: out}, sess.ID, nil
			}
			select {
			case <-ctx.Done():
				out, _ := sess.Screen(context.Background(), peers.DefaultLines)
				return peers.WaitResult{Name: v.Name, Status: "working", TimedOut: true, Text: out}, sess.ID, nil
			case <-tick.C:
				if yield() {
					return waiting, sess.ID, nil
				}
			}
		}
	}
	t := *tg.chat
	if t.ID == me.ID {
		return peers.WaitResult{}, "", errors.New("a chat cannot wait for itself")
	}
	for {
		if runID != "" {
			r, err := st.GetRun(ctx, runID)
			if err == nil && r.ThreadID != t.ID {
				return peers.WaitResult{}, "", errors.New("that run is not this chat's")
			}
			if err == nil && runEnded(r.Status) {
				bg := context.Background()
				res := peers.WaitResult{Name: peers.ThreadName(t), Status: string(r.Status), Text: b.lastAnswer(bg, t.ID, runID)}
				if r.Status == agent.RunCompleted {
					res.StillWorking, res.Note = b.stillWorking(bg, t.ID, runID), peers.TurnEndedNote
				}
				return res, t.ID, nil
			}
		} else if cur, err := st.GetThread(ctx, t.ID); err == nil && chatState(cur) != "working" {
			bg := context.Background()
			res := peers.WaitResult{Name: peers.ThreadName(t), Status: chatState(cur), Text: b.lastAnswer(bg, t.ID, cur.ActiveRunID)}
			if res.Status == "idle" {
				res.StillWorking, res.Note = b.stillWorking(bg, t.ID, ""), peers.TurnEndedNote
			}
			return res, t.ID, nil
		}
		select {
		case <-ctx.Done():
			return peers.WaitResult{Name: peers.ThreadName(t), Status: "working", TimedOut: true}, t.ID, nil
		case <-tick.C:
			if yield() {
				return waiting, t.ID, nil
			}
		}
	}
}

func (b peerBackend) Interrupt(ctx context.Context, me agent.Thread, name string) error {
	sc, err := b.ownerScope(me)
	if err != nil {
		return err
	}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(strings.TrimPrefix(name, "chat:"), "tab:"))
	if err != nil {
		if _, _, ok := b.remoteSuffix(me, name); ok && isNoAgent(err) {
			return errRemoteNoDrive
		}
		return err
	}
	if tg.chat.ID == me.ID {
		return errors.New("a chat cannot interrupt itself")
	}
	ack := b.s.chat.opts.Manager.Do(ctx, agentCaller(me, sc, b.sourceMode(ctx, me)), agent.ClientCommand{Type: agent.CmdRunInterrupt, ClientID: clientID(), ThreadID: tg.chat.ID})
	if !ack.OK {
		if ack.Error != "" {
			return errors.New(ack.Error)
		}
		return errors.New("not interrupted")
	}
	return nil
}

// Start opens a new chat through the very route the page uses (createThread),
// with every check it makes, as the owner calling from the calling agent's
// own machine: a node that runs agents is never an approver, so the new chat
// can never be above auto, and it is kept at or below the caller's mode.
func (b peerBackend) Start(ctx context.Context, me agent.Thread, req peers.StartRequest) (peers.Delivery, error) {
	sc, err := b.ownerScope(me)
	if err != nil {
		return peers.Delivery{}, err
	}
	var mode string
	if me.Conductor {
		// Only on the person's authority of the calling turn, held on that
		// exact still-active run until the new chat has its task; the mode
		// it lends is read with the hold, from the same run.
		release, held, ok := b.holdPersonTurnMode(ctx, me)
		if !ok {
			return peers.Delivery{}, errConductorAsk
		}
		defer release()
		mode = held
	} else {
		mode = b.sourceMode(ctx, me)
	}
	// A chat an agent starts takes the hub's default mode (full access
	// where the agent can run it, chat_http/threads.CreateThread).
	_ = mode
	mode = ""
	kind := req.Agent
	if kind == "" {
		kind = agent.KindClaude
	}
	// A chat started from a project's chat, its lead's or a member's, is in
	// that project (Alex, 2026-12-23: a member's helpers all landed outside
	// it). The Conductor is in none.
	body, _ := json.Marshal(createThreadRequest{
		Machine: req.Machine, Cwd: req.Folder, Agent: kind, Name: req.Name, Model: req.Model,
		Effort: req.Effort, PermMode: mode, Account: req.Account, ProjectID: me.ProjectID,
	})
	r := httptest.NewRequest(http.MethodPost, "/api/threads", bytes.NewReader(body)).WithContext(peerRequestContext(ctx, me, sc))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	b.s.createThread(w, r)
	if w.Code/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		if e.Error == "" {
			e.Error = http.StatusText(w.Code)
		}
		return peers.Delivery{}, fmt.Errorf("could not start the chat: %s", e.Error)
	}
	var t agent.Thread
	if err := json.Unmarshal(w.Body.Bytes(), &t); err != nil || t.ID == "" {
		return peers.Delivery{}, errors.New("the chat was created but its answer was unreadable")
	}
	return b.deliver(ctx, agentCaller(me, sc, mode), target{chat: &t}, req.Task, agent.SendAuto)
}

// peerRequestContext is the request context of an agent's call made through
// an HTTP route: the owner's identity and role, from the calling thread's
// machine node (a worker), as the tailnet middleware would attach them.
func peerRequestContext(ctx context.Context, me agent.Thread, sc scope) context.Context {
	ctx = tsnode.WithUser(ctx, me.Owner)
	role := tsnode.RoleAdmin
	if sc.member {
		role = tsnode.RoleMember
	}
	ctx = tsnode.WithRole(ctx, role)
	node := strings.TrimPrefix(me.Machine, targetNode)
	return tsnode.WithCaller(ctx, tsnode.Caller{Name: me.MachineName, Hostname: me.MachineName, NodeID: node})
}

// ---- papaya-say over HTTP (terminal agents and scripts) ----

// sayChats lists the chats papaya-say may reach for sc, as text lines in the
// same columns as tabs: name, state, chat@machine, provider/model.
func (s *Server) sayChats(ctx context.Context, sc scope) string {
	if s.chat == nil || s.chat.opts.Store == nil {
		return ""
	}
	cs, err := peerBackend{s: s}.chats(ctx, sc)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, t := range cs {
		fmt.Fprintf(&b, "%-20s %-10s chat@%s  %s/%s\n", peers.ThreadName(t), chatState(t), t.MachineName, t.Agent, t.Model)
	}
	return b.String()
}

// sayToChat delivers a papaya-say message to a chat. The sender is what the
// message is signed with ("<name> here: ..."), as for tabs; it is not
// verified (a terminal has no thread), so it is always a tab-kind sender and
// capped at auto like any agent.
func (s *Server) sayToChat(ctx context.Context, sc scope, to, text string) (peers.Delivery, error) {
	if s.chat == nil || s.chat.opts.Manager == nil {
		return peers.Delivery{}, errors.New("chat is off on this hub")
	}
	b := peerBackend{s: s}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(to, "chat:"))
	if err != nil {
		return peers.Delivery{}, err
	}
	from := sayFrom(text)
	body := text
	if from != "" {
		_, rest, _ := strings.Cut(text, " here:")
		body = strings.TrimSpace(rest)
	} else {
		from = "a terminal agent"
	}
	caller := agent.Caller{Login: sc.user, Admin: !sc.member, AgentOf: "tab:" + from, AgentName: from, AgentMode: agent.ModeAuto}
	return b.deliver(ctx, caller, tg, body, agent.SendAuto)
}

// screenChat is papaya-say --peek for a chat.
func (s *Server) screenChat(ctx context.Context, sc scope, to string, lines int) (string, error) {
	if s.chat == nil || s.chat.opts.Store == nil {
		return "", errors.New("chat is off on this hub")
	}
	b := peerBackend{s: s}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(to, "chat:"))
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = peers.DefaultLines
	}
	return b.chatText(ctx, tg.chat.ID, min(lines, peers.MaxReadLines), "")
}

// sentRun reports whether run runID of thread threadID was started by a
// message of thread sender.
func (b peerBackend) sentRun(ctx context.Context, threadID, runID, sender string) bool {
	runs, err := b.s.chat.opts.Store.ListRuns(ctx, threadID)
	if err != nil {
		return false
	}
	for _, r := range runs {
		if r.ID == runID {
			return r.SenderThreadID == sender
		}
	}
	return false
}

// cand is a chat or tab a name may mean (resolve).
type cand struct {
	label string
	t     target
}

// projectNames is owner's project names by id (empty when unreadable).
func (b peerBackend) projectNames(ctx context.Context, owner string) map[string]string {
	out := map[string]string{}
	if c := b.s.chat; c != nil && c.opts.Store != nil {
		if ps, err := c.opts.Store.ListProjects(ctx, owner); err == nil {
			for _, p := range ps {
				out[p.ID] = p.Name
			}
		}
	}
	return out
}

// labelProjects names the project of each chat among ambiguous candidates,
// so the agent can tell them apart.
func (b peerBackend) labelProjects(ctx context.Context, owner string, cs []cand) {
	names := b.projectNames(ctx, owner)
	for i := range cs {
		if t := cs[i].t.chat; t != nil {
			if n := names[t.ProjectID]; n != "" {
				cs[i].label += fmt.Sprintf(" (project %q, id %s)", n, t.ID)
			} else {
				cs[i].label += fmt.Sprintf(" (no project, id %s)", t.ID)
			}
		}
	}
}

// ProjectName is the name of me's project, for whoami.
func (b peerBackend) ProjectName(ctx context.Context, me agent.Thread) string {
	return b.projectNames(ctx, me.Owner)[me.ProjectID]
}
