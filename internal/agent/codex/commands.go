package codex

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/version"
)

// Everything here writes lines for the agent. A line is logged by the runner
// as a hub line and comes back through Apply, which is where state changes:
// these methods change nothing themselves, so a replayed log and a live
// session end in the same state.

// request writes one JSON-RPC request. id is the outbox row's id: it is the
// runner write id and the id Codex answers with.
func (s *session) request(id, method string, params map[string]any) error {
	if id == "" {
		return fmt.Errorf("codex: %s needs an id", method)
	}
	return s.w.Write(id, mustJSON(map[string]any{"id": id, "method": method, "params": params}), nil)
}

// Initialize writes the handshake request, alone: nothing that depends on
// its answer is written before the answer (OpenSession).
//
// The thread's permission mode is checked here against what this launch may
// run: a process whose handshake was refused is never opened, since
// OpenSession needs the handshake's answer.
func (s *session) Initialize(id string, opt agent.LaunchOptions) error {
	if _, err := policyFor(s.mode); err != nil {
		return err
	}
	if s.mode == agent.ModeFull && !opt.AllowFullAccess {
		return fmt.Errorf("codex: full access for thread %s needs explicit authorization", s.thread.ID)
	}
	return s.request(id, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "papaya", "title": "Papaya", "version": version.Version},
	})
}

// OpenSession implements agent.SessionStager: the "initialized" notification,
// then thread/start, or thread/resume once Codex has minted the thread's id.
// The request names the policies of the thread's permission mode; its answer
// is checked against them before the session counts as open. It names no
// model: the model comes with each turn.
func (s *session) OpenSession(id string, opt agent.LaunchOptions) error {
	if id == "" {
		return fmt.Errorf("codex: opening the session needs an id")
	}
	if s.proc == "" || !s.initOK || s.retired != "" {
		return fmt.Errorf("codex: the agent has not answered the handshake")
	}
	pol, err := policyFor(s.mode)
	if err != nil {
		return err
	}
	if s.thread.Cwd == "" {
		return fmt.Errorf("codex: thread %s has no folder", s.thread.ID)
	}
	params := map[string]any{
		"cwd": s.thread.Cwd, "approvalPolicy": pol.approval, "approvalsReviewer": pol.reviewer, "sandbox": pol.start,
	}
	if opt.AppendSystemPrompt != "" {
		params["developerInstructions"] = opt.AppendSystemPrompt
	}
	method := "thread/start"
	if s.known != "" {
		if !agent.ValidNativeSession(s.known) {
			return fmt.Errorf("codex: thread %s has a session id that cannot be resumed", s.thread.ID)
		}
		method, params["threadId"] = "thread/resume", s.known
		// Papaya already stores the transcript. Returning it again can exceed
		// the runner line limit and lose the entire resume acknowledgement.
		params["excludeTurns"] = true
	}
	if err := s.w.Write(id+".n", mustJSON(map[string]any{"method": "initialized"}), nil); err != nil {
		return err
	}
	if err := s.request(id+".m", "model/list", map[string]any{"limit": 100}); err != nil {
		return err
	}
	return s.request(id, method, params)
}

// StartTurn writes turn/start. The line is built when the run starts, which
// can be before any process exists, so the thread is always named by
// agent.SessionPlaceholder: the hub's sender holds the row until the running
// process has opened its session (NativeSession) and fills the id in.
//
// Every turn names the policies of the thread's mode, and the model and the
// effort its run is pinned to when it has them: without an explicit effort
// Codex falls back to its config file, which may name one the model rejects.
func (s *session) StartTurn(in agent.TurnInput) error {
	if in.MessageID == "" {
		return fmt.Errorf("codex: a message needs an id")
	}
	var input []map[string]any
	var redact []string
	growth := 0
	for i, a := range in.Attachments {
		if a.Kind != agent.AttachImage || !slices.Contains(agent.ImageTypes, a.Mime) {
			return fmt.Errorf("codex: only PNG and JPEG images are supported")
		}
		data := a.Placeholder
		if len(a.Data) > 0 && len(a.Data) <= agent.MaxImageBytes {
			data = base64.StdEncoding.EncodeToString(a.Data)
		} else if len(a.Data) == 0 && data != "" && a.Size > 0 && a.Size <= agent.MaxImageBytes {
			growth += base64.StdEncoding.EncodedLen(int(a.Size)) - len(data)
		} else {
			return fmt.Errorf("codex: missing or oversized image %q", a.Name)
		}
		input = append(input, map[string]any{"type": "image", "url": "data:" + a.Mime + ";base64," + data})
		redact = append(redact, fmt.Sprintf("/params/input/%d/url", i))
	}
	if in.Text != "" {
		input = append(input, map[string]any{"type": "text", "text": in.Text})
	} else if len(input) == 0 {
		return fmt.Errorf("codex: a message needs text or an image")
	}
	placeholder := agent.SessionPlaceholder(s.thread.ID)
	if strings.Contains(in.Text, placeholder) || strings.Contains(in.MessageID, placeholder) {
		// the sender replaces exactly one occurrence: the line must not hold
		// the placeholder anywhere but in the thread's place
		return fmt.Errorf("codex: the message contains a reserved marker")
	}
	pol, err := policyFor(s.mode)
	if err != nil {
		return err
	}
	params := map[string]any{
		"threadId":            placeholder,
		"input":               input,
		"clientUserMessageId": in.MessageID,
		"approvalPolicy":      pol.approval,
		"approvalsReviewer":   pol.reviewer,
		"sandboxPolicy":       map[string]any{"type": pol.sandbox},
	}
	if m := modelID(in.Model); m != "" {
		params["model"] = m
	}
	if in.Effort != "" {
		params["effort"] = in.Effort
	}
	line := mustJSON(map[string]any{"id": in.MessageID, "method": "turn/start", "params": params})
	if len(line)+growth > agent.MaxInlineEncodedSize {
		return fmt.Errorf("codex: message too large, send fewer or smaller images")
	}
	return s.w.Write(in.MessageID, line, redact)
}

// Steer adds a message to the running turn (turn/steer), on the turn Codex
// announced: expectedTurnId makes Codex refuse it if that turn has moved on
// (the refusal comes back as agent.SteerRefused and the message becomes the
// next turn).
func (s *session) Steer(in agent.TurnInput) error {
	if in.MessageID == "" || in.Text == "" {
		return fmt.Errorf("codex: a steer needs an id and text")
	}
	if len(in.Attachments) > 0 {
		return fmt.Errorf("codex: queue images as a new message")
	}
	if !s.SteerReady() {
		return fmt.Errorf("codex: no announced turn to add the message to yet")
	}
	return s.request(in.MessageID, "turn/steer", map[string]any{
		"threadId":            s.native,
		"expectedTurnId":      s.turnID,
		"input":               []map[string]any{{"type": "text", "text": in.Text}},
		"clientUserMessageId": in.MessageID,
	})
}

// SteerReady implements agent.SteerReady: Codex has announced the open turn
// and its id.
func (s *session) SteerReady() bool {
	return s.turnOpen && s.turnStarted && s.turnID != "" && s.native != "" && s.retired == ""
}

// Interrupt stops the open turn. It is refused until Codex has announced the
// turn (turn/started): a stop sent before the provider has registered the
// prompt can be ignored.
func (s *session) Interrupt(id string) error {
	if !s.turnOpen || !s.turnStarted || s.turnID == "" || s.native == "" {
		return fmt.Errorf("codex: no turn is running that can be stopped yet")
	}
	return s.request(id, "turn/interrupt", map[string]any{"threadId": s.native, "turnId": s.turnID})
}

func (s *session) SetModel(string, string) error {
	return fmt.Errorf("codex: the model is chosen with each message")
}

func (s *session) SetPermissionMode(string, string) error {
	return fmt.Errorf("codex: the permission mode is fixed when the chat starts")
}

func (s *session) SetMCPServers(string, map[string]agent.MCPServer) error {
	return fmt.Errorf("codex: MCP servers are set in its own configuration")
}

// Respond answers a server request of Codex. requestID is the stored id and
// proc the agent process the caller believes asked. It refuses, without
// writing anything: a request that is not pending, one from another process
// (Codex's request ids start at 0 in every process, so an old decision must
// never answer a newer request), and a decision that does not fit.
//
// An approval is for the one action shown: "allow for the session" is never
// sent, nor any change of Codex's own rules. A request of a kind this driver
// does not know can only be declined.
func (s *session) Respond(requestID, proc string, r agent.Response) error {
	if s.retired != "" {
		return agent.ErrProcessRetired
	}
	req, ok := s.byID[requestID]
	if !ok || req.Status != agent.ReqPending || req.Proc != proc || proc != s.proc {
		return agent.ErrRequestClosed
	}
	asked, ok := s.asks[req.ID]
	if !ok || s.requests[req.NativeID] != req {
		return agent.ErrRequestClosed
	}
	if len(r.Answers) > 0 {
		return fmt.Errorf("codex: a %s request takes a decision, not answers", req.Kind)
	}
	var answer map[string]any
	switch r.Decision {
	case agent.DecideAllow:
		if !asked.known {
			return fmt.Errorf("codex: this request can only be declined")
		}
		if asked.decisions != nil && !asked.accept {
			return fmt.Errorf("codex: the agent does not offer to accept this request")
		}
		answer = map[string]any{"result": map[string]any{"decision": "accept"}}
	case agent.DecideAllowSession:
		return fmt.Errorf("codex: a request cannot be allowed for the session")
	case agent.DecideDeny, agent.DecideCancel:
		switch {
		case asked.known && r.Decision == agent.DecideCancel:
			answer = map[string]any{"result": map[string]any{"decision": "cancel"}}
		case strings.HasSuffix(asked.method, "/requestApproval"):
			answer = map[string]any{"result": map[string]any{"decision": "decline"}}
		default:
			answer = map[string]any{"error": map[string]any{"code": -32601, "message": "not supported by this client"}}
		}
	default:
		return fmt.Errorf("codex: unknown decision %q", r.Decision)
	}
	// the id goes back exactly as it came: a number stays a number
	answer["id"] = asked.raw
	// The write id names this request, so a retried answer is the same write
	// and the runner applies it once.
	return s.w.Write("resp:"+req.ID, mustJSON(answer), nil)
}
