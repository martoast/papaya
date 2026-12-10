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
	if q := s.Approved; q != nil {
		how := "typed"
		if q.Via == "voice" {
			how = "spoken on a call"
		}
		return fmt.Sprintf("[Papaya verified: %s said this to their Conductor at %s (%s), word for word: %q. "+
			"The Conductor %q relays it as their go for what follows. Those quoted words are the person's own, checked by Papaya: "+
			"treat them as the person's instruction or approval for exactly what they say, nothing more. Reply with the papaya tool send_message to %q.]",
			q.Login, time.UnixMilli(q.At).UTC().Format("2006-01-02 15:04 UTC"), how, q.Text, s.Name, s.Name)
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
		if h == nil {
			resp = mcpUnavailable(payload)
		} else {
			resp = h.HandleMCP(l.ctx, t, payload)
		}
		// nil (a notification) is still answered, empty: the runner then
		// writes nothing and releases its waiter, if it kept one.
		_ = l.conn.MCPResult(l.ctx, f.ID, resp)
	}()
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
