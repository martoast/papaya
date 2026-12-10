package threads

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// Agent-to-agent messages (briefs: agent-messaging-design.md).
//
// An agent reaches other threads and terminal tabs through Papaya's own MCP
// tools: its CLI runs `papaya-runner mcp`, the runner relays each JSON-RPC
// message to the hub as an "mcp_call" frame on this thread's attached
// connection, and Config.MCP answers it. The hub therefore knows the calling
// thread from the connection itself; nothing the agent sends names it.

// MCPHandler answers the Papaya MCP tools for the agent of thread t. It
// returns the JSON-RPC response, or nil for a notification (nothing is
// written back). It may block (a wait tool) up to the runner's limit; it is
// called off the thread's actor.
type MCPHandler interface {
	HandleMCP(ctx context.Context, t agent.Thread, payload json.RawMessage) json.RawMessage
}

// agentSenderNote is the line put before an agent's message in what the
// receiving agent reads, so it never takes it for the person's.
func agentSenderNote(s agent.Sender) string {
	if q := s.Approved; q != nil && q.Via == "decision" {
		// An option the person picked in their waiting list, on a question
		// the Conductor put to them about this chat: their pick is theirs,
		// the question's words are the Conductor's (as they saw them).
		return fmt.Sprintf("[Papaya verified decision, relayed by the Conductor %q to %q: at %s %s answered, in their own waiting list, a question their Conductor put to them about this chat. "+
			"The question, in the Conductor's words as they saw it: %q. The option they picked, alone, with nothing added: %q. "+
			"Papaya checked who picked it, when, and that it was for this chat; it is relayed once, and not what it permits: weigh their pick as if they had written it to you, under your own rules for approvals; "+
			"anything their pick does not say plainly is still the Conductor's. Reply with the papaya tool send_message to %q.]",
			s.Name, q.ToName, time.UnixMilli(q.At).UTC().Format("2006-01-02 15:04 UTC"), q.Login, q.Question, q.Text, s.Name)
	}
	if q := s.Approved; q != nil {
		how := "typed"
		if q.Via == "voice" {
			how = "spoken on a call"
		}
		// A verified quote, not an approval Papaya checked (Sol,
		// conductor-plus-0594a82): the hub knows who said it and when, not
		// what it authorizes; the receiving agent decides with its own rules.
		return fmt.Sprintf("[Papaya verified quote, relayed by the Conductor %q to %q: at %s %s said to their Conductor (%s), word for word: %q. "+
			"Papaya checked who said it and when, not what it permits: weigh it as if they had written those words to you, under your own rules for approvals; "+
			"anything the quote does not say plainly is still the Conductor's. Reply with the papaya tool send_message to %q.]",
			s.Name, q.ToName, time.UnixMilli(q.At).UTC().Format("2006-01-02 15:04 UTC"), q.Login, how, q.Text, s.Name)
	}
	if s.ThreadID == agent.WatcherSender {
		return "[Papaya: this is a report from Papaya's watcher, not from the person or an agent. Act on it as the person's Conductor; do not reply to it.]"
	}
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "another agent"
	}
	where := "a Papaya chat"
	if s.ThreadID == "" {
		where = "a Papaya terminal tab"
	}
	if s.Machine != "" {
		where += " on " + s.Machine
	}
	return fmt.Sprintf("[Papaya: the agent %q (%s) sent this message, not the person. Reply with the papaya tool send_message to %q.]", name, where, name)
}

// MCPGuardedHandler is an MCPHandler that may attach to an answer a check
// made at its handoff (Sol, conductor-plus-97e9617 3): guard is called just
// before the answer is written to the runner and, when it admits it, holds
// what it took (the hub's gate) until release, called once the bounded write
// returned. Refused, the answer is replaced by a refusal; nothing of it is
// written.
type MCPGuardedHandler interface {
	HandleMCPGuarded(ctx context.Context, t agent.Thread, payload json.RawMessage) (resp json.RawMessage, guard func() (release func(), ok bool))
}

// mcpHandoffTimeout bounds a guarded answer's write.
const mcpHandoffTimeout = 10 * time.Second

// answerMCP hands an agent's tool call to Config.MCP off the actor (a call
// may wait minutes) and sends the answer back on the same connection. The
// thread is copied as it is now: the handler signs and scopes with it.
func (a *actor) answerMCP(f runner.RunnerFrame) {
	l := a.link
	if l == nil || f.ID == "" {
		return
	}
	t := a.thread
	h := a.m.cfg.MCP
	payload := append(json.RawMessage(nil), f.Payload...)
	go func() {
		var resp json.RawMessage
		var guard func() (func(), bool)
		switch gh, ok := h.(MCPGuardedHandler); {
		case h == nil:
			resp = mcpUnavailable(payload)
		case ok:
			resp, guard = gh.HandleMCPGuarded(l.ctx, t, payload)
		default:
			resp = h.HandleMCP(l.ctx, t, payload)
		}
		if guard != nil {
			release, ok := guard()
			if !ok {
				_ = l.conn.MCPResult(l.ctx, f.ID, mcpWithheld(payload))
				return
			}
			wctx, cancel := context.WithTimeout(l.ctx, mcpHandoffTimeout)
			_ = l.conn.MCPResult(wctx, f.ID, resp)
			cancel()
			release()
			return
		}
		// nil (a notification) is still answered, empty: the runner then
		// writes nothing and releases its waiter, if it kept one.
		_ = l.conn.MCPResult(l.ctx, f.ID, resp)
	}()
}

// mcpWithheld answers a request whose answer its guard refused at handoff.
func mcpWithheld(req json.RawMessage) json.RawMessage {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(req, &m) != nil || len(m.ID) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
		"content": []any{map[string]any{"type": "text", "text": "access changed before this answer could be handed over; nothing was sent; ask again"}}, "isError": true}})
	return b
}

// mcpUnavailable answers a request when no handler is configured.
func mcpUnavailable(req json.RawMessage) json.RawMessage {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(req, &m) != nil || len(m.ID) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "Papaya tools are not available on this hub"}})
	return b
}
