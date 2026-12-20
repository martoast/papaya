package claude

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// Everything here writes one line for the agent. The line is logged by the
// runner as a hub line and comes back through Apply, which is where state
// changes: these methods change nothing themselves, so a replayed log and a
// live session end in the same state.

// control writes one control request. id is the outbox row's id: it is the
// runner write id and the request id the agent answers with.
func (s *session) control(id, subtype string, fields map[string]any, redact []string) error {
	if id == "" {
		return fmt.Errorf("claude: %s needs an id", subtype)
	}
	req := map[string]any{"subtype": subtype}
	for k, v := range fields {
		req[k] = v
	}
	line := mustJSON(map[string]any{"type": "control_request", "request_id": id, "request": req})
	return s.w.Write(id, line, redact)
}

// Initialize is the first line of every process.
func (s *session) Initialize(id string, opt agent.LaunchOptions) error {
	f := map[string]any{}
	if opt.AppendSystemPrompt != "" {
		f["appendSystemPrompt"] = opt.AppendSystemPrompt
	}
	return s.control(id, "initialize", f, nil)
}

// userLine builds a user message: images first as base64 image blocks (PDFs
// as document blocks), then the text, as verified in 02 section 2.1b. Every
// attachment with a path on the machine adds a line naming it to the text.
// redact points at every inline data field, so the runner's log never holds
// the bytes.
//
// The size budget is on the whole serialized line, text and envelope
// included (12 R5). An inline attachment that also has a path is dropped to
// its path line when it does not fit; one with no path (an image the hub
// sends inline only) cannot be dropped, so the message is refused instead,
// before anything is written.
func (s *session) userLine(in agent.TurnInput, priority string) (json.RawMessage, []string, error) {
	if in.MessageID == "" {
		return nil, nil, fmt.Errorf("claude: a message needs an id")
	}
	type inline struct {
		block   map[string]any
		encoded int // base64 length of the bytes, whether present or a placeholder
		stub    int // what the line holds for them now
		path    bool
	}
	text := in.Text
	var blocks []inline
	for _, a := range in.Attachments {
		kind := agent.AttachFile
		if a.Kind == agent.AttachImage {
			kind = agent.AttachImage
		}
		if a.RemotePath != "" {
			text += fmt.Sprintf("\n[Attached %s %q is saved at: %s]", kind, a.Name, a.RemotePath)
		}
		var data string
		var encoded int
		switch {
		case len(a.Data) > 0:
			data = base64.StdEncoding.EncodeToString(a.Data)
			encoded = len(data)
		case a.Placeholder != "" && a.Size > 0:
			data = a.Placeholder
			encoded = base64.StdEncoding.EncodedLen(int(a.Size))
		default:
			if a.RemotePath == "" {
				return nil, nil, fmt.Errorf("claude: attachment %q has neither bytes nor a path", a.Name)
			}
			continue
		}
		typ := "image"
		if strings.HasPrefix(a.Mime, "application/pdf") {
			typ = "document"
		}
		blocks = append(blocks, inline{
			block:   map[string]any{"type": typ, "source": map[string]any{"type": "base64", "media_type": a.Mime, "data": data}},
			encoded: encoded, stub: len(data), path: a.RemotePath != "",
		})
	}
	build := func() (json.RawMessage, []string, int) {
		var content any = text
		var redact []string
		grow := 0
		if len(blocks) > 0 {
			list := make([]map[string]any, 0, len(blocks)+1)
			for i, b := range blocks {
				list = append(list, b.block)
				redact = append(redact, fmt.Sprintf("/message/content/%d/source/data", i))
				grow += b.encoded - b.stub
			}
			// An empty text block is refused by the Messages API: a message
			// of images alone carries none.
			if text != "" {
				list = append(list, map[string]any{"type": "text", "text": text})
			}
			content = list
		}
		m := map[string]any{
			"type": "user", "uuid": in.MessageID, "parent_tool_use_id": nil,
			"message": map[string]any{"role": "user", "content": content},
		}
		if priority != "" {
			m["priority"] = priority
		}
		line := mustJSON(m)
		return line, redact, len(line) + grow
	}
	line, redact, size := build()
	for size > agent.MaxInlineEncodedSize && len(blocks) > 0 {
		last := blocks[len(blocks)-1]
		if !last.path {
			return nil, nil, fmt.Errorf("claude: the images of this message are %d bytes encoded, over the %d limit; send fewer or smaller images",
				size, agent.MaxInlineEncodedSize)
		}
		// Over the budget: the path line already in the text is all the
		// agent gets of this one.
		blocks = blocks[:len(blocks)-1]
		line, redact, size = build()
	}
	if size > agent.MaxInlineEncodedSize {
		// the text and the path lines alone are over the budget: refuse, so the
		// caller rejects the message before anything is written
		return nil, nil, fmt.Errorf("claude: the message is %d bytes, over the %d limit", size, agent.MaxInlineEncodedSize)
	}
	return line, redact, nil
}

// StartTurn sends a user message that opens a turn.
func (s *session) StartTurn(in agent.TurnInput) error {
	line, redact, err := s.userLine(in, "")
	if err != nil {
		return err
	}
	return s.w.Write(in.MessageID, line, redact)
}

// Steer sends a message into the running turn. "next" lets tool calls in
// flight finish; "now" would cancel them.
func (s *session) Steer(in agent.TurnInput) error {
	line, redact, err := s.userLine(in, "next")
	if err != nil {
		return err
	}
	return s.w.Write(in.MessageID, line, redact)
}

func (s *session) Interrupt(id string) error { return s.control(id, "interrupt", nil, nil) }

// StopTask stops one background task (agent.TaskStopper): the stop_task
// control request, by the task id the agent gave it.
func (s *session) StopTask(id, taskID string) error {
	if taskID == "" {
		return fmt.Errorf("claude: stop_task needs a task id")
	}
	return s.control(id, "stop_task", map[string]any{"task_id": taskID}, nil)
}

func (s *session) SetModel(id, model string) error {
	if model == "" || model == "default" {
		// Back to the account's own default (a message's own model ended,
		// threads/driver.go): set_model with no model, as the SDK's
		// setModel(undefined). "default" itself is never sent.
		return s.control(id, "set_model", nil, nil)
	}
	return s.control(id, "set_model", map[string]any{"model": model}, nil)
}

func (s *session) SetPermissionMode(id, mode string) error {
	native, err := nativeMode(mode)
	if err != nil {
		return err
	}
	return s.control(id, "set_permission_mode", map[string]any{"mode": native}, nil)
}

// SetMCPServers registers servers after boot. Header values never reach the
// runner's log.
func (s *session) SetMCPServers(id string, servers map[string]agent.MCPServer) error {
	var redact []string
	for name, srv := range servers {
		for h := range srv.Headers {
			redact = append(redact, "/request/servers/"+pointerEscape(name)+"/headers/"+pointerEscape(h))
		}
	}
	sort.Strings(redact)
	return s.control(id, "mcp_set_servers", map[string]any{"servers": servers}, redact)
}

func pointerEscape(sv string) string {
	return strings.ReplaceAll(strings.ReplaceAll(sv, "~", "~0"), "/", "~1")
}

// ErrNoOpenRequest is returned by Respond when the request is not pending any
// more (answered, withdrawn by the agent, closed with its turn or process) or
// belongs to an agent process other than the one named.
var ErrNoOpenRequest = agent.ErrRequestClosed

// ErrProcessRetired is returned by Respond once the agent process has broken
// the approval protocol: no answer is written to it again.
var ErrProcessRetired = agent.ErrProcessRetired

// Respond answers a permission request, a question or a plan. requestID is the
// stored id and proc the agent process the caller believes asked. It refuses,
// without writing anything: a request that is not pending, one from another
// process (the agent reuses its own request ids, so an old decision must never
// answer a newer request), and a decision that does not fit the request.
func (s *session) Respond(requestID, proc string, r agent.Response) error {
	if s.retired != "" {
		return ErrProcessRetired
	}
	req, ok := s.byID[requestID]
	if !ok || req.Status != agent.ReqPending || req.Proc != proc || proc != s.proc {
		return ErrNoOpenRequest
	}
	// What was asked is stored with the request itself and never changes, so
	// the answer is always built from the action the person was shown.
	asked, ok := s.reqInput[req.ID]
	if !ok || s.requests[req.NativeID] != req {
		return ErrNoOpenRequest
	}
	nativeRequestID := req.NativeID
	session := sessionSuggestions(asked.Suggestions)
	switch req.Kind {
	case agent.ReqQuestion:
		switch r.Decision {
		case "":
			if len(r.Answers) == 0 {
				return fmt.Errorf("claude: a question needs answers")
			}
		case agent.DecideDeny, agent.DecideCancel:
			if len(r.Answers) > 0 {
				return fmt.Errorf("claude: a question cannot be answered and refused at once")
			}
		default:
			return fmt.Errorf("claude: a question takes answers, not %q", r.Decision)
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
		if r.Decision == agent.DecideCancel {
			resp["interrupt"] = true // refuse the plan and stop the turn
		}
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
