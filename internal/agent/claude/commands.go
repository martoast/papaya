package claude

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// Everything here writes one line for the agent. The line is logged by the
// runner as a hub line and comes back through Apply, which is where state
// changes: these methods change nothing themselves, so a replayed log and a
// live session end in the same state.

func (s *session) control(subtype string, fields map[string]any, redact []string) error {
	s.nextID++
	id := fmt.Sprintf("h%d", s.nextID)
	req := map[string]any{"subtype": subtype}
	for k, v := range fields {
		req[k] = v
	}
	line := mustJSON(map[string]any{"type": "control_request", "request_id": id, "request": req})
	return s.w.Write(id, line, redact)
}

// Initialize is the first line of every process.
func (s *session) Initialize(opt agent.LaunchOptions) error {
	f := map[string]any{}
	if opt.AppendSystemPrompt != "" {
		f["appendSystemPrompt"] = opt.AppendSystemPrompt
	}
	return s.control("initialize", f, nil)
}

func (s *session) userLine(in agent.TurnInput, priority string) (json.RawMessage, error) {
	if in.MessageID == "" {
		return nil, fmt.Errorf("claude: a message needs an id")
	}
	text := in.Text
	var blocks []map[string]any
	inline := 0
	for _, a := range in.Attachments {
		kind := "file"
		if a.Kind == "image" {
			kind = "image"
		}
		text += fmt.Sprintf("\n[Attached %s %q is saved at: %s]", kind, a.Name, a.RemotePath)
		if len(a.Data) == 0 {
			continue
		}
		enc := base64.StdEncoding.EncodeToString(a.Data)
		if inline+len(enc) > agent.MaxInlineEncodedSize {
			continue // over the budget: the path line above is all the agent gets
		}
		inline += len(enc)
		typ := "image"
		if strings.HasPrefix(a.Mime, "application/pdf") {
			typ = "document"
		}
		blocks = append(blocks, map[string]any{"type": typ, "source": map[string]any{"type": "base64", "media_type": a.Mime, "data": enc}})
	}
	var content any = text
	if len(blocks) > 0 {
		content = append(blocks, map[string]any{"type": "text", "text": text})
	}
	m := map[string]any{
		"type": "user", "uuid": in.MessageID, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": content},
	}
	if priority != "" {
		m["priority"] = priority
	}
	// The budget is on the whole serialized line, text and envelope included
	// (12 R5). Drop inline blocks from the end until it fits; each dropped
	// attachment keeps its path line in the text.
	line := mustJSON(m)
	for len(line) > agent.MaxInlineEncodedSize && len(blocks) > 0 {
		blocks = blocks[:len(blocks)-1]
		if len(blocks) == 0 {
			m["message"] = map[string]any{"role": "user", "content": text}
		} else {
			m["message"] = map[string]any{"role": "user", "content": append(append([]map[string]any{}, blocks...), map[string]any{"type": "text", "text": text})}
		}
		line = mustJSON(m)
	}
	return line, nil
}

// StartTurn sends a user message that opens a turn.
func (s *session) StartTurn(in agent.TurnInput) error {
	line, err := s.userLine(in, "")
	if err != nil {
		return err
	}
	return s.w.Write(in.MessageID, line, nil)
}

// Steer sends a message into the running turn. "next" lets tool calls in
// flight finish; "now" would cancel them.
func (s *session) Steer(in agent.TurnInput) error {
	line, err := s.userLine(in, "next")
	if err != nil {
		return err
	}
	return s.w.Write(in.MessageID, line, nil)
}

func (s *session) Interrupt() error { return s.control("interrupt", nil, nil) }

func (s *session) SetModel(model string) error {
	return s.control("set_model", map[string]any{"model": model}, nil)
}

func (s *session) SetPermissionMode(mode string) error {
	native, err := nativeMode(mode)
	if err != nil {
		return err
	}
	return s.control("set_permission_mode", map[string]any{"mode": native}, nil)
}

// SetMCPServers registers servers after boot. Header values never reach the
// runner's log.
func (s *session) SetMCPServers(servers map[string]agent.MCPServer) error {
	var redact []string
	for name, srv := range servers {
		for h := range srv.Headers {
			redact = append(redact, "/request/servers/"+pointerEscape(name)+"/headers/"+pointerEscape(h))
		}
	}
	return s.control("mcp_set_servers", map[string]any{"servers": servers}, redact)
}

func pointerEscape(sv string) string {
	return strings.ReplaceAll(strings.ReplaceAll(sv, "~", "~0"), "/", "~1")
}

// ErrNoOpenRequest is returned by Respond when the request is not pending any
// more: answered, withdrawn by the agent, or closed with its turn or process.
var ErrNoOpenRequest = fmt.Errorf("claude: the request is no longer open")

// Respond answers a permission request, a question or a plan. It refuses,
// without writing anything, a request that is not pending and a decision that
// does not fit the kind of request.
func (s *session) Respond(nativeRequestID string, r agent.Response) error {
	req, pending := s.requests[nativeRequestID]
	asked, ok := s.reqInput[nativeRequestID]
	if !pending || !ok || req.Status != agent.ReqPending {
		return ErrNoOpenRequest
	}
	session := sessionSuggestions(asked.Suggestions)
	switch req.Kind {
	case agent.ReqQuestion:
		if r.Decision != "" && r.Decision != agent.DecideCancel && r.Decision != agent.DecideDeny {
			return fmt.Errorf("claude: a question takes answers, not %q", r.Decision)
		}
		if r.Decision == "" && len(r.Answers) == 0 {
			return fmt.Errorf("claude: a question needs answers")
		}
	default:
		if len(r.Answers) > 0 {
			return fmt.Errorf("claude: a %s request takes a decision, not answers", req.Kind)
		}
		switch r.Decision {
		case agent.DecideAllow, agent.DecideDeny, agent.DecideCancel:
		case agent.DecideAllowSession:
			if req.Kind == agent.ReqPlan || len(session) == 0 {
				return fmt.Errorf("claude: this request cannot be allowed for the session")
			}
		default:
			return fmt.Errorf("claude: unknown decision %q", r.Decision)
		}
	}
	resp := map[string]any{"toolUseID": asked.ToolUseID}
	switch {
	case req.Kind == agent.ReqQuestion && len(r.Answers) > 0:
		var in struct {
			Questions json.RawMessage `json:"questions"`
		}
		_ = json.Unmarshal(asked.Input, &in)
		resp["behavior"] = "allow"
		resp["updatedInput"] = map[string]any{"questions": in.Questions, "answers": r.Answers}
	case req.Kind == agent.ReqPlan && r.Decision != agent.DecideAllow:
		msg := r.Feedback
		if msg == "" {
			msg = "Stop here and wait for the user to approve the plan."
		}
		resp["behavior"], resp["message"] = "deny", msg
	case r.Decision == agent.DecideAllow, r.Decision == agent.DecideAllowSession:
		resp["behavior"] = "allow"
		resp["updatedInput"] = asked.Input
		if r.Decision == agent.DecideAllowSession {
			resp["updatedPermissions"] = session
		}
	default:
		msg := r.Feedback
		if msg == "" {
			msg = "The user denied this."
		}
		resp["behavior"], resp["message"] = "deny", msg
		if r.Decision == agent.DecideCancel {
			resp["interrupt"] = true
		}
	}
	line := mustJSON(map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "success", "request_id": nativeRequestID, "response": resp},
	})
	// The write id names this request line, so a retried answer is the same
	// write and the runner applies it once.
	return s.w.Write("resp:"+req.ID, line, nil)
}
