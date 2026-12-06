package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

type session struct {
	thread agent.Thread
	w      agent.Writer
	mode   string
	known  string // last confirmed ACP sessionId (survives restarts for session/resume)

	proc            string
	retired         string
	initOK          bool
	native          string              // sessionId confirmed open on the current process
	availModels     map[string]struct{} // raw ACP modelIds reported by open_session
	currentACPModel string              // raw ACP modelId currently active on the session

	intents map[string]intent
	pending map[string]*pendingReq

	turnOpen bool
	turnMsg  string
	usage    json.RawMessage

	textBlock    *streamBlock
	thoughtBlock *streamBlock
	blockSeq     int
	tools        map[string]*agent.Item
	requests     map[string]*agent.Request // raw JSON id string -> request
	asks         map[string]ask            // stored request id -> ask
}

type intent struct {
	m    rpc
	proc string
}

type pendingReq struct {
	kind        string // initialize | open_session | turn | set_model | turn_set_model
	writeID     string
	msg         string
	model       string
	foldedModel string
}

type ask struct {
	raw     json.RawMessage
	allowID string
	denyID  string
	rawKey  string
}

type streamBlock struct {
	itemID string
	typ    string
	pos    int64
	text   strings.Builder
}

type rpc struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func newSession(t agent.Thread, w agent.Writer) *session {
	s := &session{thread: t, w: w, mode: t.PermMode, known: t.NativeSessionID}
	s.resetProcess()
	return s
}

func (s *session) resetProcess() {
	s.proc, s.retired, s.initOK, s.native = "", "", false, ""
	s.availModels = nil
	s.currentACPModel = ""
	s.intents = map[string]intent{}
	s.pending = map[string]*pendingReq{}
	s.requests = map[string]*agent.Request{}
	s.asks = map[string]ask{}
	s.tools = map[string]*agent.Item{}
	s.endTurn()
}

func (s *session) endTurn() {
	s.turnOpen, s.turnMsg, s.usage = false, "", nil
	s.textBlock, s.thoughtBlock = nil, nil
	s.blockSeq = 0
}

// NativeSession implements agent.SessionOpener.
func (s *session) NativeSession() string { return s.native }

// IdleOK implements agent.Session.
func (s *session) IdleOK() bool { return !s.turnOpen && len(s.requests) == 0 }

// Flush implements agent.Session.
func (s *session) Flush(_ int64) []agent.Update { return nil }

func (s *session) writeRPC(writeID string, msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return s.w.Write(writeID, b, nil)
}

// Initialize implements agent.Session (stage 1 of SessionStager).
func (s *session) Initialize(id string, _ agent.LaunchOptions) error {
	return s.writeRPC(id, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"fs": map[string]any{"readTextFile": false, "writeTextFile": false},
			},
		},
	})
}

// OpenSession implements agent.SessionStager (stage 2: session/new or session/resume).
func (s *session) OpenSession(id string, opt agent.LaunchOptions) error {
	servers := []any{}
	if opt.PapayaTools {
		servers = append(servers, papayaToolsServer(s.thread.ID))
	}
	if !s.initOK {
		return fmt.Errorf("gemini: cannot open session before initialize succeeds")
	}
	if s.known != "" {
		return s.writeRPC(id, map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "session/resume",
			"params": map[string]any{
				"sessionId":  s.known,
				"cwd":        s.thread.Cwd,
				"mcpServers": servers,
			},
		})
	}
	return s.writeRPC(id, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/new",
		"params": map[string]any{
			"cwd":        s.thread.Cwd,
			"mcpServers": servers,
		},
	})
}

// papayaToolsServer is the Papaya MCP server as an ACP stdio server. The
// session line is written to the agent's stdin, where the runner replaces no
// placeholder, so the command is a shell that runs the runner by the path
// the runner puts in the agent's environment (PAPAYA_RUNNER_EXE); the server
// inherits the rest of that environment (PAPAYA_MCP_TOKEN, _PROC, _SOCK) from
// the agent. Nothing secret is in the line.
func papayaToolsServer(threadID string) map[string]any {
	script := `exec "$PAPAYA_RUNNER_EXE"`
	for _, a := range agent.PapayaToolsArgs(threadID) {
		script += " '" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return map[string]any{
		"name":    agent.PapayaToolsServer,
		"command": "/bin/sh",
		"args":    []string{"-c", script},
		"env":     []any{},
	}
}

// resolveACPModel maps a folded base model ID + effort (e.g. "gemini-4-neon", "high")
// back to the raw ACP modelId ("gemini-4-neon-high") reported by open_session.
func (s *session) resolveACPModel(model, effort string) string {
	if model == "" || model == "default" {
		return ""
	}
	if len(s.availModels) == 0 {
		if effort != "" && !hasEffortSuffix(model) {
			return model + "-" + effort
		}
		return model
	}
	if effort != "" {
		cand := model + "-" + effort
		if _, ok := s.availModels[cand]; ok {
			return cand
		}
	}
	if _, ok := s.availModels[model]; ok {
		return model
	}
	for _, ef := range []string{"medium", "high", "low", "minimal", "xhigh", "max"} {
		cand := model + "-" + ef
		if _, ok := s.availModels[cand]; ok {
			return cand
		}
	}
	return model
}

func hasEffortSuffix(id string) bool {
	low := strings.ToLower(id)
	for _, ef := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		if strings.HasSuffix(low, "-"+ef) {
			return true
		}
	}
	return false
}

func foldACPModelID(id string, avail map[string]struct{}) string {
	low := strings.ToLower(id)
	for _, ef := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		suf := "-" + ef
		if strings.HasSuffix(low, suf) && len(id) > len(suf) {
			base := id[:len(id)-len(suf)]
			// Fold if another effort variant exists in avail.
			count := 0
			for _, other := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
				if _, ok := avail[base+"-"+other]; ok {
					count++
				}
			}
			if count >= 2 {
				return base
			}
		}
	}
	return id
}

// StartTurn implements agent.Session.
func (s *session) StartTurn(in agent.TurnInput) error {
	sid := s.native
	if sid == "" {
		sid = agent.SessionPlaceholder(s.thread.ID)
	}
	if target := s.resolveACPModel(in.Model, in.Effort); target != "" && target != s.currentACPModel {
		_ = s.writeRPC("turn-model:"+in.MessageID, map[string]any{
			"jsonrpc": "2.0",
			"id":      "turn-model:" + in.MessageID,
			"method":  "session/set_model",
			"params":  map[string]any{"sessionId": sid, "modelId": target},
		})
	}
	return s.writeRPC(in.MessageID, map[string]any{
		"jsonrpc": "2.0",
		"id":      in.MessageID,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]string{{"type": "text", "text": in.Text}},
		},
	})
}

func (s *session) Steer(_ agent.TurnInput) error {
	return fmt.Errorf("gemini: steering a running turn is not supported")
}

// Interrupt implements agent.Session.
func (s *session) Interrupt(id string) error {
	sid := s.native
	if sid == "" {
		return fmt.Errorf("gemini: no open session to interrupt")
	}
	return s.writeRPC(id, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params":  map[string]any{"sessionId": sid},
	})
}

func (s *session) SetModel(id, model string) error {
	sid := s.native
	if sid == "" {
		return fmt.Errorf("gemini: no open session to switch model")
	}
	if model == "" || model == "default" {
		return fmt.Errorf("gemini: model name is required")
	}
	acpModel := s.resolveACPModel(model, s.thread.Effort)
	return s.writeRPC(id, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/set_model",
		"params":  map[string]any{"sessionId": sid, "modelId": acpModel},
	})
}

func (s *session) SetPermissionMode(_, _ string) error {
	return fmt.Errorf("gemini: live permission mode switching is not supported")
}

func (s *session) SetMCPServers(_ string, _ map[string]agent.MCPServer) error {
	return fmt.Errorf("gemini: dynamic MCP servers are not supported")
}

// Respond implements agent.Session for ACP session/request_permission.
func (s *session) Respond(requestID, proc string, r agent.Response) error {
	if s.retired != "" || proc == "" || proc != s.proc {
		return agent.ErrRequestClosed
	}
	a, ok := s.asks[requestID]
	if !ok {
		return agent.ErrRequestClosed
	}
	optID := a.denyID
	if r.Decision == agent.DecideAllow || r.Decision == agent.DecideAllowSession {
		optID = a.allowID
	}
	if optID == "" {
		return agent.ErrRequestClosed
	}
	return s.writeRPC("resp:"+requestID, map[string]any{
		"jsonrpc": "2.0",
		"id":      a.raw,
		"result": map[string]any{
			"outcome": map[string]any{
				"outcome":  "selected",
				"optionId": optID,
			},
		},
	})
}

func hasID(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func ourID(raw json.RawMessage) (string, bool) {
	var id string
	if json.Unmarshal(raw, &id) != nil || id == "" {
		return "", false
	}
	return id, true
}

// Apply implements agent.Session.
func (s *session) Apply(line runner.Line) ([]agent.Update, error) {
	switch line.Src {
	case runner.SrcRunner:
		return s.applyRunner(line)
	case runner.SrcHub:
		return s.applyHub(line)
	case runner.SrcAgent:
		return s.applyAgent(line)
	}
	return nil, nil
}

func (s *session) applyRunner(line runner.Line) ([]agent.Update, error) {
	var ev runner.Event
	if err := json.Unmarshal(line.Line, &ev); err != nil {
		return nil, nil
	}
	switch ev.Event {
	case runner.EventStart:
		out := s.closeOpenState(line.Time, "agent restarted")
		s.resetProcess()
		s.proc = ev.Proc
		return out, nil

	case runner.EventWritten:
		in, ok := s.intents[ev.ID]
		if !ok {
			return nil, nil
		}
		delete(s.intents, ev.ID)
		if in.proc != "" && in.proc != s.proc {
			return nil, nil
		}
		return s.commitIntent(ev.ID, in.m, line.Seq, line.Time), nil

	case runner.EventWriteFailed:
		delete(s.intents, ev.ID)
		return nil, nil

	case runner.EventExit:
		if ev.Proc != "" && ev.Proc != s.proc {
			return nil, nil
		}
		why := "agent exited"
		if ev.Reason == "killed" {
			why = "agent was stopped"
		}
		out := s.closeOpenState(line.Time, why)
		s.resetProcess()
		return out, nil
	}
	return nil, nil
}

func (s *session) closeOpenState(nowMS int64, why string) []agent.Update {
	var out []agent.Update
	for _, req := range s.requests {
		out = append(out, agent.Update{RequestCancelled: req.ID})
	}
	if s.turnOpen {
		out = append(out, s.finishBlocks(nowMS)...)
		out = append(out, agent.Update{TurnEnd: &agent.TurnEnd{
			Status:  agent.RunFailed,
			Failure: &agent.Failure{Class: agent.FailAgentExit, Message: why},
		}})
	}
	return out
}

func (s *session) applyHub(line runner.Line) ([]agent.Update, error) {
	if line.Proc != "" && line.Proc != s.proc {
		return nil, nil
	}
	var m rpc
	if err := json.Unmarshal(line.Line, &m); err != nil {
		return nil, nil
	}
	if line.ID != "" {
		s.intents[line.ID] = intent{m: m, proc: line.Proc}
	}
	return nil, nil
}

func (s *session) commitIntent(writeID string, m rpc, seq, nowMS int64) []agent.Update {
	switch m.Method {
	case "initialize":
		if id, ok := ourID(m.ID); ok {
			s.pending[id] = &pendingReq{kind: "initialize", writeID: writeID}
		}
	case "session/new", "session/resume":
		if id, ok := ourID(m.ID); ok {
			s.pending[id] = &pendingReq{kind: "open_session", writeID: writeID}
		}
	case "session/set_model":
		if id, ok := ourID(m.ID); ok {
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			kind := "set_model"
			if strings.HasPrefix(id, "turn-model:") {
				kind = "turn_set_model"
			}
			s.pending[id] = &pendingReq{kind: kind, writeID: writeID, model: p.ModelID, foldedModel: foldACPModelID(p.ModelID, s.availModels)}
		}
	case "session/prompt":
		if id, ok := ourID(m.ID); ok {
			s.pending[id] = &pendingReq{kind: "turn", writeID: writeID, msg: id}
			s.turnOpen = true
			s.turnMsg = id
			s.textBlock, s.thoughtBlock = nil, nil
			s.blockSeq = 0
			return []agent.Update{{Run: &agent.RunUpdate{Status: agent.RunRunning}}}
		}
	default:
		// Answer to a server request (session/request_permission).
		if hasID(m.ID) && m.Method == "" {
			rawKey := string(bytes.TrimSpace(m.ID))
			if req, ok := s.requests[rawKey]; ok {
				delete(s.requests, rawKey)
				delete(s.asks, req.ID)
				req.Status = agent.ReqResolved
				req.ResolvedAt = nowMS
				cp := *req
				return []agent.Update{{Request: &cp}}
			}
		}
	}
	_ = seq
	return nil
}

func (s *session) applyAgent(line runner.Line) ([]agent.Update, error) {
	if line.Proc != "" && line.Proc != s.proc {
		return nil, nil
	}
	var m rpc
	if err := json.Unmarshal(line.Line, &m); err != nil {
		return nil, nil
	}

	// 1. Response to one of our requests.
	if hasID(m.ID) && m.Method == "" {
		id, ok := ourID(m.ID)
		if !ok {
			return nil, nil
		}
		req, ok := s.pending[id]
		if !ok {
			return nil, nil
		}
		delete(s.pending, id)
		return s.handleResponse(req, m, line.Time), nil
	}

	// 2. Server request from agy (session/request_permission).
	if hasID(m.ID) && m.Method == "session/request_permission" {
		return s.handlePermissionRequest(m, line.Seq, line.Time), nil
	}

	// 3. Server notification (session/update).
	if m.Method == "session/update" {
		return s.handleSessionUpdate(m.Params, line.Seq, line.Time), nil
	}
	return nil, nil
}

func (s *session) handleResponse(req *pendingReq, m rpc, nowMS int64) []agent.Update {
	switch req.kind {
	case "initialize":
		if m.Error != nil {
			return []agent.Update{{Control: &agent.ControlOutcome{
				ID: req.writeID, Subtype: "initialize", OK: false, Error: m.Error.Message,
			}}}
		}
		var res struct {
			ProtocolVersion int `json:"protocolVersion"`
			AgentInfo       struct {
				Version string `json:"version"`
			} `json:"agentInfo"`
		}
		_ = json.Unmarshal(m.Result, &res)
		if res.ProtocolVersion <= 0 {
			return []agent.Update{{Control: &agent.ControlOutcome{
				ID: req.writeID, Subtype: "initialize", OK: false, Error: "gemini did not confirm ACP protocol version",
			}}}
		}
		s.initOK = true
		out := []agent.Update{}
		if res.AgentInfo.Version != "" {
			v := res.AgentInfo.Version
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{AgentVersion: &v}})
		}
		out = append(out, agent.Update{Control: &agent.ControlOutcome{
			ID: req.writeID, Subtype: "initialize", OK: true, Verified: true,
		}})
		return out

	case "open_session":
		if m.Error != nil {
			return []agent.Update{{Control: &agent.ControlOutcome{
				ID: req.writeID, Subtype: "open_session", OK: false, Error: m.Error.Message,
			}}}
		}
		var res struct {
			SessionID string `json:"sessionId"`
			Modes     struct {
				CurrentModeID string `json:"currentModeId"`
			} `json:"modes"`
			Models struct {
				CurrentModelID  string `json:"currentModelId"`
				AvailableModels []struct {
					ModelID string `json:"modelId"`
					Name    string `json:"name"`
				} `json:"availableModels"`
			} `json:"models"`
		}
		_ = json.Unmarshal(m.Result, &res)
		if !agent.ValidNativeSession(res.SessionID) {
			return []agent.Update{{Control: &agent.ControlOutcome{
				ID: req.writeID, Subtype: "open_session", OK: false, Error: "gemini returned an invalid session id",
			}}}
		}
		s.native = res.SessionID
		s.known = res.SessionID
		s.availModels = make(map[string]struct{}, len(res.Models.AvailableModels))
		for _, am := range res.Models.AvailableModels {
			if am.ModelID != "" {
				s.availModels[am.ModelID] = struct{}{}
			}
		}
		s.currentACPModel = res.Models.CurrentModelID
		sid := res.SessionID
		var models []agent.ModelOption
		seenFolded := map[string]bool{}
		for _, am := range res.Models.AvailableModels {
			if am.ModelID == "" {
				continue
			}
			fid := foldACPModelID(am.ModelID, s.availModels)
			if seenFolded[fid] {
				continue
			}
			seenFolded[fid] = true
			lbl := am.Name
			if fid != am.ModelID {
				for _, ef := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
					paren := " (" + ef + ")"
					if strings.HasSuffix(strings.ToLower(strings.TrimSpace(lbl)), paren) {
						lbl = strings.TrimSpace(lbl[:len(strings.TrimSpace(lbl))-len(paren)])
						break
					}
				}
			}
			if lbl == "" {
				lbl = fid
			}
			models = append(models, agent.ModelOption{ID: fid, Label: lbl, Provider: "gemini"})
		}
		td := &agent.ThreadDelta{NativeSessionID: &sid, Models: models}
		if res.Models.CurrentModelID != "" && (s.thread.Model == "" || s.thread.Model == "default") {
			cm := foldACPModelID(res.Models.CurrentModelID, s.availModels)
			td.Model = &cm
		}
		if res.Modes.CurrentModeID != "" {
			pm := mapACPMode(res.Modes.CurrentModeID)
			td.PermMode = &pm
		}
		return []agent.Update{
			{Thread: td},
			{Control: &agent.ControlOutcome{ID: req.writeID, Subtype: "open_session", OK: true, Verified: true}},
		}

	case "turn_set_model":
		if m.Error == nil && req.model != "" {
			s.currentACPModel = req.model
		}
		return nil

	case "set_model":
		if m.Error != nil {
			return []agent.Update{{Control: &agent.ControlOutcome{
				ID: req.writeID, Subtype: "set_model", OK: false, Error: m.Error.Message,
			}}}
		}
		if req.model != "" {
			s.currentACPModel = req.model
		}
		mdl := req.foldedModel
		if mdl == "" {
			mdl = req.model
		}
		out := []agent.Update{}
		if mdl != "" {
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{Model: &mdl}})
		}
		out = append(out, agent.Update{Control: &agent.ControlOutcome{
			ID: req.writeID, Subtype: "set_model", OK: true, Verified: true,
		}})
		return out

	case "turn":
		out := s.finishBlocks(nowMS)
		var te agent.TurnEnd
		if m.Error != nil {
			msg := strings.TrimSpace(m.Error.Message)
			if msg == "" {
				msg = "Gemini failed to answer"
			}
			low := strings.ToLower(msg)
			if strings.Contains(low, "auth") || strings.Contains(low, "401") || strings.Contains(low, "unauthenticated") || m.Error.Code == -32000 {
				msg = "Gemini authentication expired; send another message to resume with a fresh token."
			}
			te = agent.TurnEnd{
				Status:  agent.RunFailed,
				Failure: &agent.Failure{Class: agent.FailAPI, Message: msg},
			}
		} else {
			var res struct {
				StopReason string          `json:"stopReason"`
				Usage      json.RawMessage `json:"usage"`
			}
			_ = json.Unmarshal(m.Result, &res)
			if len(res.Usage) > 0 {
				s.usage = res.Usage
			}
			status := agent.RunCompleted
			if res.StopReason == "cancelled" {
				status = agent.RunCancelled
			}
			te = agent.TurnEnd{Status: status, Usage: s.usage}
		}
		s.endTurn()
		out = append(out, agent.Update{TurnEnd: &te})
		return out
	}
	return nil
}

func (s *session) handleSessionUpdate(raw json.RawMessage, seq, nowMS int64) []agent.Update {
	var p struct {
		Update struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"`
			ToolCallID    string          `json:"toolCallId"`
			Title         string          `json:"title"`
			Kind          string          `json:"kind"`
			Status        string          `json:"status"`
			RawInput      json.RawMessage `json:"rawInput"`
			RawOutput     json.RawMessage `json:"rawOutput"`
		} `json:"update"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	u := p.Update
	switch u.SessionUpdate {
	case "agent_message_chunk":
		text := extractTextChunk(u.Content)
		if text == "" {
			return nil
		}
		var out []agent.Update
		if s.thoughtBlock != nil {
			out = append(out, s.finishBlock(s.thoughtBlock, nowMS))
			s.thoughtBlock = nil
		}
		if s.textBlock == nil {
			s.blockSeq++
			s.textBlock = &streamBlock{
				itemID: fmt.Sprintf("it_%s_%d", s.turnMsg, s.blockSeq),
				typ:    agent.ItemAssistantMessage,
				pos:    seqPos(seq),
			}
		}
		s.textBlock.text.WriteString(text)
		out = append(out, agent.Update{Stream: &agent.StreamUpdate{
			ItemID: s.textBlock.itemID,
			Type:   agent.ItemAssistantMessage,
			Text:   s.textBlock.text.String(),
			Pos:    s.textBlock.pos,
		}})
		return out

	case "agent_thought_chunk":
		text := extractTextChunk(u.Content)
		if text == "" {
			return nil
		}
		if s.thoughtBlock == nil {
			s.blockSeq++
			s.thoughtBlock = &streamBlock{
				itemID: fmt.Sprintf("it_%s_%d", s.turnMsg, s.blockSeq),
				typ:    agent.ItemReasoning,
				pos:    seqPos(seq),
			}
		}
		s.thoughtBlock.text.WriteString(text)
		return []agent.Update{{Stream: &agent.StreamUpdate{
			ItemID: s.thoughtBlock.itemID,
			Type:   agent.ItemReasoning,
			Text:   s.thoughtBlock.text.String(),
			Pos:    s.thoughtBlock.pos,
		}}}

	case "tool_call", "tool_call_update":
		if u.ToolCallID == "" {
			return nil
		}
		var out []agent.Update
		if s.textBlock != nil {
			out = append(out, s.finishBlock(s.textBlock, nowMS))
			s.textBlock = nil
		}
		if s.thoughtBlock != nil {
			out = append(out, s.finishBlock(s.thoughtBlock, nowMS))
			s.thoughtBlock = nil
		}
		it, exists := s.tools[u.ToolCallID]
		if !exists {
			it = &agent.Item{
				ID:        "tc_" + u.ToolCallID,
				ThreadID:  s.thread.ID,
				Type:      agent.ItemTool,
				Status:    agent.ItemRunning,
				Pos:       seqPos(seq),
				StartedAt: nowMS,
			}
			s.tools[u.ToolCallID] = it
		}
		it.UpdatedAt = nowMS
		switch u.Status {
		case "completed":
			it.Status = agent.ItemCompleted
			it.CompletedAt = nowMS
		case "failed":
			it.Status = agent.ItemFailed
			it.CompletedAt = nowMS
		}
		summary := u.Title
		if summary == "" {
			summary = u.Kind
		}
		if summary == "" {
			summary = "Tool"
		}
		body, _ := json.Marshal(map[string]any{
			"name":   summary,
			"kind":   u.Kind,
			"input":  u.RawInput,
			"output": u.RawOutput,
		})
		it.Payload = body
		cp := *it
		out = append(out, agent.Update{Item: &cp})
		return out
	}
	return nil
}

func (s *session) handlePermissionRequest(m rpc, seq, nowMS int64) []agent.Update {
	var p struct {
		ToolCall struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Kind       string          `json:"kind"`
			RawInput   json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return nil
	}
	allowID, denyID := "allow", "deny"
	for _, o := range p.Options {
		if strings.Contains(o.Kind, "allow") || o.OptionID == "allow" {
			allowID = o.OptionID
		}
		if strings.Contains(o.Kind, "reject") || o.OptionID == "deny" {
			denyID = o.OptionID
		}
	}
	rawKey := string(bytes.TrimSpace(m.ID))
	reqID := fmt.Sprintf("req_%s_%d", s.proc, seq)
	title := p.ToolCall.Title
	if title == "" {
		title = p.ToolCall.Kind
	}
	if title == "" {
		title = "Tool permission"
	}
	payload, _ := json.Marshal(map[string]any{
		"tool":  title,
		"kind":  p.ToolCall.Kind,
		"input": p.ToolCall.RawInput,
	})
	req := &agent.Request{
		ID:        reqID,
		ThreadID:  s.thread.ID,
		Kind:      agent.ReqTool,
		Status:    agent.ReqPending,
		Proc:      s.proc,
		Payload:   payload,
		CreatedAt: nowMS,
	}
	s.requests[rawKey] = req
	s.asks[reqID] = ask{
		raw:     append(json.RawMessage(nil), m.ID...),
		allowID: allowID,
		denyID:  denyID,
		rawKey:  rawKey,
	}
	cp := *req
	return []agent.Update{{Request: &cp}}
}

func (s *session) finishBlocks(nowMS int64) []agent.Update {
	var out []agent.Update
	if s.thoughtBlock != nil {
		out = append(out, s.finishBlock(s.thoughtBlock, nowMS))
		s.thoughtBlock = nil
	}
	if s.textBlock != nil {
		out = append(out, s.finishBlock(s.textBlock, nowMS))
		s.textBlock = nil
	}
	return out
}

// seqPos places an item in the timeline as the other adapters do (the log
// line that first produced it, times 100), so it sorts after the person's
// message, which the manager puts at (applied seq)*100+50.
func seqPos(seq int64) int64 { return seq * 100 }

func (s *session) finishBlock(b *streamBlock, nowMS int64) agent.Update {
	var body json.RawMessage
	if b.typ == agent.ItemAssistantMessage {
		body, _ = json.Marshal(agent.AssistantMessage{Text: b.text.String(), Final: true})
	} else {
		body, _ = json.Marshal(agent.Reasoning{Text: b.text.String()})
	}
	return agent.Update{Item: &agent.Item{
		ID:          b.itemID,
		ThreadID:    s.thread.ID,
		Type:        b.typ,
		Status:      agent.ItemCompleted,
		Payload:     body,
		Pos:         b.pos,
		StartedAt:   nowMS,
		CompletedAt: nowMS,
		UpdatedAt:   nowMS,
	}}
}

func extractTextChunk(raw json.RawMessage) string {
	var c struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &c) == nil && c.Type == "text" {
		return c.Text
	}
	return ""
}

func mapACPMode(modeID string) string {
	switch modeID {
	case "accept-edits":
		return agent.ModeAcceptEdits
	case "plan":
		return agent.ModePlan
	case "auto":
		return agent.ModeAuto
	default:
		return agent.ModeSupervised
	}
}
