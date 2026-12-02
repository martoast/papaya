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
	return mustJSON(m), nil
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

// Respond answers a permission request, a question or a plan.
func (s *session) Respond(nativeRequestID string, r agent.Response) error {
	asked, ok := s.reqInput[nativeRequestID]
	if !ok {
		return fmt.Errorf("claude: no open request %q", nativeRequestID)
	}
	resp := map[string]any{"toolUseID": asked.ToolUseID}
	switch {
	case asked.ToolName == "AskUserQuestion" && len(r.Answers) > 0:
		var in struct {
			Questions json.RawMessage `json:"questions"`
		}
		_ = json.Unmarshal(asked.Input, &in)
		resp["behavior"] = "allow"
		resp["updatedInput"] = map[string]any{"questions": in.Questions, "answers": r.Answers}
	case asked.ToolName == "ExitPlanMode" && r.Decision != agent.DecideAllow:
		msg := r.Feedback
		if msg == "" {
			msg = "Stop here and wait for the user to approve the plan."
		}
		resp["behavior"], resp["message"] = "deny", msg
	case r.Decision == agent.DecideAllow, r.Decision == agent.DecideAllowSession:
		resp["behavior"] = "allow"
		resp["updatedInput"] = asked.Input
		if r.Decision == agent.DecideAllowSession {
			var keep []json.RawMessage
			for _, sug := range asked.Suggestions {
				var d struct {
					Destination string `json:"destination"`
				}
				if json.Unmarshal(sug, &d) == nil && d.Destination == "session" {
					keep = append(keep, sug)
				}
			}
			if len(keep) > 0 {
				resp["updatedPermissions"] = keep
			}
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
	return s.w.Write("resp:"+nativeRequestID, line, nil)
}
