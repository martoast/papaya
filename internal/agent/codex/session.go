package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/martoast/papaya/internal/usage"
	"reflect"
	"sort"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// session turns one thread's runner lines into updates. It holds only what is
// needed to interpret the next line: our requests awaiting an answer, the
// open turn, its open items and Codex's open requests.
//
// Apply is deterministic. Feeding the same lines in the same order always
// produces the same updates with the same ids, which is what makes replaying
// a runner log after a crash safe (docs/chat/03-data-model.md section 3.6).
type session struct {
	thread agent.Thread
	w      agent.Writer
	// mode is the thread's permission mode, fixed for the life of the
	// session: Codex is told its policies when the session opens and again
	// with every turn.
	mode string
	// known is the thread id Codex minted, from the thread record or learned
	// from an answer: what a later process resumes. Unlike native it outlives
	// the process.
	known string

	proc string // the running agent process instance, from the runner's start event
	// retired is set when this process failed to start as asked, or broke the
	// protocol in a way that makes approvals unsafe. No request of it is
	// accepted or answered again and no session of it is used; only a new
	// process clears it.
	retired string
	initOK  bool   // the running process answered the handshake
	native  string // the thread id the running process confirmed open

	// hub lines logged but not yet reported written, by write id: the hub's
	// intent. Effects are applied at the runner's "written" event (12 R1).
	intents map[string]intent
	// our requests Codex has not answered yet, by JSON-RPC id
	pending map[string]*pendingReq

	// the turn in progress
	turnOpen    bool
	turnMsg     string          // id of the message that opened it
	turnID      string          // Codex's id of it, from the turn/start answer or turn/started
	turnStarted bool            // Codex announced it (turn/started)
	lastText    *agent.Item     // newest assistant text item of the turn
	usage       json.RawMessage // newest token usage of the turn
	failure     *agent.Failure  // from a final "error" notification, for the turn's end

	blocks   map[string]*block         // agent message and reasoning items still streaming, by Codex item id
	items    map[string]*agent.Item    // open items, by key (Codex item id, or id#n for the files of a change)
	outBytes map[string]int64          // Codex item id -> live output bytes so far
	requests map[string]*agent.Request // Codex request id as received -> request (this process only)
	byID     map[string]*agent.Request // stored request id -> request
	reqItem  map[string]*agent.Item    // Codex request id -> its approval card
	asks     map[string]ask            // stored request id -> what was asked, for the answer
}

// intent is a hub line that is logged but not yet known to be delivered.
type intent struct {
	m    rpc
	proc string
}

// pendingReq is a request of ours that Codex has not answered.
type pendingReq struct {
	kind    string // initialize | open_session | turn | interrupt
	writeID string
	msg     string // turn: the message id
	resume  string // open_session: the thread id asked for, "" for a new thread
}

// ask is what a server request of Codex asked, kept for its answer.
type ask struct {
	raw       json.RawMessage // the request id exactly as received
	method    string
	sig       string   // method and params, to tell a repeated request from a reused id
	known     bool     // a kind this driver can allow
	decisions []string // availableDecisions, when the request carried them
	accept    bool     // they include "accept"
	item      string   // Codex id of the item it is about
}

type block struct {
	itemID string
	typ    string
	pos    int64
	text   strings.Builder
	part   int // reasoning: the summary or content part the text is in
	dirty  bool
}

func newSession(t agent.Thread, w agent.Writer) *session {
	s := &session{thread: t, w: w, mode: t.PermMode, known: t.NativeSessionID}
	s.resetProcess()
	return s
}

// resetProcess drops everything that belonged to one agent process.
func (s *session) resetProcess() {
	s.proc, s.retired, s.initOK, s.native = "", "", false, ""
	s.intents = map[string]intent{}
	s.pending = map[string]*pendingReq{}
	s.requests = map[string]*agent.Request{}
	s.byID = map[string]*agent.Request{}
	s.reqItem = map[string]*agent.Item{}
	s.asks = map[string]ask{}
	s.items = map[string]*agent.Item{}
	s.endTurn()
}

func (s *session) endTurn() {
	s.turnOpen, s.turnMsg, s.turnID, s.turnStarted = false, "", "", false
	s.lastText, s.usage, s.failure = nil, nil, nil
	s.blocks = map[string]*block{}
	s.outBytes = map[string]int64{}
}

// NativeSession implements agent.SessionOpener: the thread id the running
// process confirmed with its thread/start or thread/resume answer, "" before
// that answer and once the process is gone.
func (s *session) NativeSession() string { return s.native }

// IdleOK reports whether closing the agent now would lose nothing.
func (s *session) IdleOK() bool { return !s.turnOpen && len(s.requests) == 0 }

// ---- wire shapes (only the fields we read; everything else is ignored) ----

// rpc is one line: a request (id and method), a notification (method), or a
// response (id with result or error).
type rpc struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func hasID(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// ourID reads the id of a request of ours, which is always a string.
func ourID(raw json.RawMessage) (string, bool) {
	var id string
	if json.Unmarshal(raw, &id) != nil || id == "" {
		return "", false
	}
	return id, true
}

// nativeKey is the id of a server request as a map key: its JSON text, so the
// number 0 and the string "0" stay apart.
func nativeKey(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

type wireItem struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Text string `json:"text"`
	// reasoning
	Summary []string `json:"summary"`
	Content []string `json:"content"`
	// commandExecution
	Command          string  `json:"command"`
	Status           string  `json:"status"`
	AggregatedOutput *string `json:"aggregatedOutput"`
	ExitCode         *int    `json:"exitCode"`
	// fileChange
	Changes []struct {
		Path string `json:"path"`
		Kind struct {
			Type string `json:"type"`
		} `json:"kind"`
		Diff string `json:"diff"`
	} `json:"changes"`
	// mcpToolCall
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

type wireTurn struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Error  *wireError `json:"error"`
}

type wireError struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codexErrorInfo"`
}

// pos places an item in the timeline: the log line that first produced it,
// times 100, plus a counter within that line. It never moves afterwards.
func pos(seq int64, n int) int64 { return seq*100 + int64(n) }

// mustJSON encodes a payload or a line this package built itself. Every value
// passed to it is one of this package's own structs or maps of plain values,
// so encoding cannot fail. Should it ever, the result is a JSON object that
// says so, which the reader of the item or the agent will reject visibly,
// rather than a panic that would take the hub down.
func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"encodingError": err.Error()})
	}
	return b
}

// id builds an item or request id. Every id carries the thread, because
// Codex's request ids repeat across threads and across processes of one
// thread, and the store keys items globally.
func (s *session) id(parts ...string) string {
	return s.thread.ID + "/" + strings.Join(parts, ":")
}

func (s *session) item(id string, p int64, typ string, status agent.ItemStatus, payload any, at int64) *agent.Item {
	return &agent.Item{
		ID: id, ThreadID: s.thread.ID, Pos: p, Type: typ, Status: status,
		Payload: mustJSON(payload), StartedAt: at, UpdatedAt: at,
	}
}

func itemUpdate(it *agent.Item) agent.Update {
	c := *it
	return agent.Update{Item: &c}
}

// maxStoredOutput caps what an item keeps of a command's output or a diff.
// The full text stays in the runner log.
const maxStoredOutput = 256 << 10

func tail(sv string, max int) (string, bool) {
	if len(sv) <= max {
		return sv, false
	}
	return sv[len(sv)-max:], true
}

// ---- Apply ----

// Apply feeds one runner log line.
func (s *session) Apply(line runner.Line) ([]agent.Update, error) {
	if line.Src == runner.SrcRunner {
		return s.applyRunner(line), nil
	}
	// Agent and hub lines are about one process. A line that names no process,
	// or names another than the running one, changes nothing: the output or
	// intent of a process that has been replaced, or of an unknown one, must
	// never be attributed to the running process.
	if line.Proc == "" || line.Proc != s.proc {
		return nil, nil
	}
	var m rpc
	if err := json.Unmarshal(line.Line, &m); err != nil {
		return nil, nil // not ours to interpret; the log keeps it
	}
	switch {
	case line.Src == runner.SrcHub:
		s.applyHub(line, m)
	case line.Src != runner.SrcAgent:
	case m.Method != "" && hasID(m.ID):
		return s.applyServerRequest(line, m), nil
	case m.Method != "":
		return s.applyNotification(line, m), nil
	case hasID(m.ID):
		return s.applyResponse(line, m), nil
	}
	return nil, nil
}

// Flush returns the text of blocks that changed since the last call.
func (s *session) Flush(int64) []agent.Update {
	var dirty []*block
	for _, b := range s.blocks {
		if b.dirty {
			dirty = append(dirty, b)
		}
	}
	sort.Slice(dirty, func(i, j int) bool {
		if dirty[i].pos != dirty[j].pos {
			return dirty[i].pos < dirty[j].pos
		}
		return dirty[i].itemID < dirty[j].itemID
	})
	var out []agent.Update
	for _, b := range dirty {
		b.dirty = false
		out = append(out, agent.Update{Stream: &agent.StreamUpdate{ItemID: b.itemID, Type: b.typ, Pos: b.pos, Text: b.text.String()}})
	}
	return out
}

// applyRunner handles the runner's own records: process start and exit, and
// the delivery of hub lines.
func (s *session) applyRunner(line runner.Line) []agent.Update {
	var ev runner.Event
	if err := json.Unmarshal(line.Line, &ev); err != nil {
		return nil
	}
	// A runner record must say which process it is about. The typed event
	// carries that identity itself; the envelope's Proc, when the runner also
	// sets it, must agree. Malformed and conflicting records change nothing.
	if ev.Proc == "" || (line.Proc != "" && line.Proc != ev.Proc) {
		return nil
	}
	switch ev.Event {
	case runner.EventStart:
		if ev.Proc == s.proc {
			return nil // a repeated record
		}
		// A new process while state of an earlier one is still held means its
		// exit record was never seen. Settle it as an exit first: nothing of
		// the old process may be carried into the new one.
		var out []agent.Update
		if s.proc != "" {
			out = s.applyExit(line, runner.Event{Event: runner.EventExit, Proc: s.proc, Reason: "replaced"})
		}
		s.resetProcess()
		s.proc = ev.Proc
		return out
	case runner.EventWritten:
		in, ok := s.intents[ev.ID]
		if !ok || ev.Proc != s.proc || in.proc != s.proc {
			return nil // unknown, already delivered, or for a process that is gone
		}
		delete(s.intents, ev.ID)
		return s.applyWritten(line, ev.ID, in.m)
	case runner.EventWriteFailed:
		if in, ok := s.intents[ev.ID]; ok && ev.Proc == s.proc && in.proc == s.proc {
			// never reached the agent: the intent is undone, and no answer to
			// it is awaited. The exit that follows settles the rest.
			delete(s.intents, ev.ID)
			if id, ok := ourID(in.m.ID); ok && in.m.Method != "" {
				if p := s.pending[id]; p != nil && p.writeID == ev.ID {
					delete(s.pending, id)
				}
			}
		}
	case runner.EventExit:
		if ev.Proc != s.proc {
			return nil // about an earlier or unknown process: the running one is untouched
		}
		return s.applyExit(line, ev)
	}
	return nil
}

// applyExit closes everything that belonged to the process that ended,
// whether or not a turn was running: its requests can never be answered, and
// hub lines it never received will not be delivered to anyone.
func (s *session) applyExit(line runner.Line, ev runner.Event) []agent.Update {
	out := s.settleOpen(line, agent.ItemFailed)
	if s.turnOpen {
		f := &agent.Failure{Class: agent.FailAgentExit, Message: fmt.Sprintf("the agent exited (%s, code %d)", ev.Reason, ev.Code), Stderr: ev.Stderr}
		out = append(out, agent.Update{TurnEnd: &agent.TurnEnd{Status: agent.RunFailed, Failure: f}})
	}
	s.resetProcess()
	return out
}

// applyHub records what the hub asked the runner to send. A hub line is
// intent only: it is durably logged, but may never reach the agent, so
// nothing an agent would have seen is changed here. One thing is registered
// at once, because Codex can answer before the runner's "written" record is
// logged: the correlation of our requests.
func (s *session) applyHub(line runner.Line, m rpc) {
	if line.ID == "" {
		return
	}
	var p *pendingReq
	switch m.Method {
	case "initialize":
		p = &pendingReq{kind: "initialize"}
	case "thread/start", "thread/resume":
		var in struct {
			ThreadID string `json:"threadId"`
		}
		_ = json.Unmarshal(m.Params, &in)
		p = &pendingReq{kind: "open_session", resume: in.ThreadID}
	case "turn/start":
		var in struct {
			ThreadID string `json:"threadId"`
			Message  string `json:"clientUserMessageId"`
		}
		_ = json.Unmarshal(m.Params, &in)
		if in.ThreadID == "" || in.ThreadID == agent.SessionPlaceholder(s.thread.ID) || !agent.ValidNativeSession(in.ThreadID) {
			// The sender fills the thread's id in before it writes. A line
			// that still holds the placeholder names no thread: it cannot be
			// placed, and opens nothing.
			return
		}
		p = &pendingReq{kind: "turn", msg: in.Message}
	case "turn/interrupt":
		p = &pendingReq{kind: "interrupt"}
	case "turn/steer":
		var in struct {
			Message string `json:"clientUserMessageId"`
		}
		_ = json.Unmarshal(m.Params, &in)
		p = &pendingReq{kind: "steer", msg: in.Message}
	case "model/list":
		p = &pendingReq{kind: "model_list"}
	}
	s.intents[line.ID] = intent{m: m, proc: s.proc}
	if id, ok := ourID(m.ID); ok && p != nil {
		if p.kind == "turn" && p.msg == "" {
			p.msg = id
		}
		p.writeID = line.ID
		s.pending[id] = p
	}
}

// applyWritten applies a hub line's effect, now that the runner has reported
// it fully written to the agent's stdin.
func (s *session) applyWritten(line runner.Line, writeID string, m rpc) []agent.Update {
	if m.Method == "" {
		// an answer of ours to a request of Codex's. It is for the stored
		// request its write id names, never for "whatever request now carries
		// that native id".
		stored, ok := strings.CutPrefix(writeID, "resp:")
		req := s.byID[stored]
		if !ok || req == nil || !hasID(m.ID) || req.NativeID != nativeKey(m.ID) || s.requests[req.NativeID] != req {
			return nil
		}
		return s.resolve(line, req, m)
	}
	id, ok := ourID(m.ID)
	p := s.pending[id]
	if !ok || p == nil || p.writeID != writeID {
		return nil
	}
	if p.kind == "turn" && !s.turnOpen && s.retired == "" {
		s.endTurn()
		s.turnOpen, s.turnMsg = true, p.msg
	}
	return nil
}

// applyResponse reads Codex's answers to our own requests. Every answer is
// reported, success or not: a refused request must be visible to the thread
// manager, which must not go on as if it had happened.
func (s *session) applyResponse(line runner.Line, m rpc) []agent.Update {
	id, ok := ourID(m.ID)
	p := s.pending[id]
	if !ok || p == nil {
		return nil // not ours, or already answered: a late or foreign response changes nothing
	}
	// An answer proves the line arrived, whatever the runner has logged so far.
	if in, ok := s.intents[p.writeID]; ok && in.proc == s.proc {
		delete(s.intents, p.writeID)
		s.applyWritten(line, p.writeID, in.m)
	}
	delete(s.pending, id)
	errText := ""
	if m.Error != nil {
		if errText = m.Error.Message; errText == "" {
			errText = "the agent refused the request"
		}
	}
	oc := &agent.ControlOutcome{ID: id, Subtype: p.kind, OK: errText == "", Error: errText, Verified: errText == ""}
	switch p.kind {
	case "initialize":
		if !oc.OK {
			return s.failStart(line, oc, "the agent refused the handshake")
		}
		s.initOK = true
		var res struct {
			UserAgent string `json:"userAgent"`
		}
		_ = json.Unmarshal(m.Result, &res)
		out := []agent.Update{{Control: oc}}
		if v := cliVersion(res.UserAgent); v != "" {
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{AgentVersion: &v}})
		}
		return out
	case "model_list":
		if !oc.OK {
			return nil
		}
		models := parseCodexModels(m.Result)
		if len(models) == 0 {
			return nil
		}
		return []agent.Update{{Thread: &agent.ThreadDelta{Models: models}}}
	case "open_session":
		if !oc.OK {
			return s.failStart(line, oc, "the agent could not open the session")
		}
		id, model, err := s.checkOpened(p, m.Result)
		if err != nil {
			oc.OK, oc.Verified, oc.Error = false, false, err.Error()
			return s.failStart(line, oc, "the session the agent opened is not the one asked for")
		}
		s.native, s.known = id, id
		mode := s.mode
		if mode == "" {
			mode = agent.ModeSupervised
		}
		d := &agent.ThreadDelta{NativeSessionID: &id, PermMode: &mode}
		if model != "" && modelID(s.thread.Model) == "" {
			d.Model = &model
		}
		ph := agent.PhaseTools
		return []agent.Update{{Control: oc}, {Thread: d}, {Thread: &agent.ThreadDelta{Phase: &ph}}}
	case "turn":
		if !s.turnOpen || s.turnMsg != p.msg {
			return nil
		}
		if !oc.OK {
			// Codex refused the turn: it never began.
			return s.finishTurn(line, agent.RunFailed, &agent.Failure{Class: agent.FailUnknown, Message: errText})
		}
		var res struct {
			Turn wireTurn `json:"turn"`
		}
		_ = json.Unmarshal(m.Result, &res)
		if s.turnID == "" {
			s.turnID = res.Turn.ID
		}
		return nil
	case "interrupt":
		// The turn ends as interrupted when Codex says so (turn/completed).
		return []agent.Update{{Control: oc}}
	case "steer":
		state := agent.SteerDelivered
		if !oc.OK {
			state = agent.SteerRefused
		}
		return []agent.Update{{Steer: &agent.SteerUpdate{MessageID: p.msg, State: state}}}
	}
	return nil
}

// failStart reports a start that failed and retires the process: it answers
// no request and gets no turn (NativeSession stays ""). Work continues only
// in a new process.
func (s *session) failStart(line runner.Line, oc *agent.ControlOutcome, reason string) []agent.Update {
	out := []agent.Update{{Control: oc}}
	out = append(out, s.settleOpen(line, agent.ItemFailed)...)
	s.retired, s.native = reason, ""
	return append(out, agent.Update{Fatal: &agent.FatalOutcome{Proc: s.proc, Reason: reason}})
}

// cliVersion reads the CLI version out of the handshake's userAgent,
// "papaya/0.160.1 (Mac OS ...) ...": the token after the first "/".
func cliVersion(userAgent string) string {
	_, rest, ok := strings.Cut(userAgent, "/")
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, " ")
	return v
}

// checkOpened reads the answer to thread/start or thread/resume and checks
// that the session Codex opened is the one asked for: the thread, the folder
// and every policy of the thread's permission mode. Codex merges what a
// request asks with its own configuration, so what it says is in force is
// what counts; on any difference the session is not used.
func (s *session) checkOpened(p *pendingReq, result json.RawMessage) (id, model string, err error) {
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model    string          `json:"model"`
		Approval json.RawMessage `json:"approvalPolicy"`
		Reviewer *string         `json:"approvalsReviewer"`
		Sandbox  *struct {
			Type string `json:"type"`
		} `json:"sandbox"`
		Cwd *string `json:"cwd"`
	}
	if json.Unmarshal(result, &res) != nil {
		return "", "", fmt.Errorf("codex: the answer that opens the session could not be read")
	}
	if !agent.ValidNativeSession(res.Thread.ID) {
		return "", "", fmt.Errorf("codex: the agent opened a session without a usable id")
	}
	if p.resume != "" && res.Thread.ID != p.resume {
		return "", "", fmt.Errorf("codex: the agent resumed another session than the one asked for")
	}
	pol, perr := policyFor(s.mode)
	if perr != nil {
		return "", "", perr
	}
	differs := func(field string) error {
		return fmt.Errorf("codex: the session opened with another %s than the chat's permission mode asks for; it is not used", field)
	}
	var got any
	if !hasID(res.Approval) || json.Unmarshal(res.Approval, &got) != nil || !reflect.DeepEqual(got, plain(pol.approval)) {
		return "", "", differs("approvalPolicy")
	}
	if res.Reviewer == nil || *res.Reviewer != pol.reviewer {
		return "", "", differs("approvalsReviewer")
	}
	if res.Sandbox == nil || res.Sandbox.Type != pol.sandbox {
		return "", "", differs("sandbox")
	}
	if res.Cwd == nil || *res.Cwd != s.thread.Cwd {
		return "", "", fmt.Errorf("codex: the session opened in another cwd than the chat's folder; it is not used")
	}
	return res.Thread.ID, res.Model, nil
}

// plain is v as encoding/json would decode it, for comparing with a decoded
// answer.
func plain(v any) any {
	var out any
	_ = json.Unmarshal(mustJSON(v), &out)
	return out
}

// ---- notifications ----

func (s *session) applyNotification(line runner.Line, m rpc) []agent.Update {
	switch m.Method {
	case "turn/started":
		var p struct {
			Turn wireTurn `json:"turn"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !s.turnOpen || s.turnStarted {
			return nil
		}
		if s.turnID == "" {
			s.turnID = p.Turn.ID
		}
		if p.Turn.ID != s.turnID {
			return nil
		}
		s.turnStarted = true
		ph := agent.PhaseConnecting
		return []agent.Update{{Run: &agent.RunUpdate{Status: agent.RunRunning}}, {Thread: &agent.ThreadDelta{Phase: &ph}}}
	case "item/started", "item/completed":
		var p struct {
			Item   json.RawMessage `json:"item"`
			TurnID string          `json:"turnId"`
		}
		var it wireItem
		if json.Unmarshal(m.Params, &p) != nil || json.Unmarshal(p.Item, &it) != nil || !s.inTurn(p.TurnID) || it.ID == "" {
			return nil
		}
		return s.applyItem(line, it, p.Item, m.Method == "item/completed")
	case "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct {
			ItemID       string `json:"itemId"`
			TurnID       string `json:"turnId"`
			Delta        string `json:"delta"`
			SummaryIndex int    `json:"summaryIndex"`
			ContentIndex int    `json:"contentIndex"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !s.inTurn(p.TurnID) || p.ItemID == "" {
			return nil
		}
		typ, part := agent.ItemAssistantMessage, 0
		if m.Method != "item/agentMessage/delta" {
			typ, part = agent.ItemReasoning, p.SummaryIndex+p.ContentIndex
		}
		b := s.block(line, p.ItemID, typ)
		if part != b.part && b.text.Len() > 0 {
			b.text.WriteString("\n\n")
		}
		b.part = part
		b.text.WriteString(p.Delta)
		b.dirty = true
	case "item/commandExecution/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			TurnID string `json:"turnId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !s.inTurn(p.TurnID) || p.ItemID == "" || p.Delta == "" {
			return nil
		}
		off := s.outBytes[p.ItemID]
		s.outBytes[p.ItemID] = off + int64(len(p.Delta))
		return []agent.Update{{Output: &agent.OutputDelta{ItemID: s.id("item", p.ItemID), Offset: off, Text: p.Delta}}}
	case "account/rateLimits/updated":
		// The account's usage windows (internal/usage), as T3 Code reads
		// them from the same notification.
		var p struct {
			RateLimits usage.CodexSnapshot `json:"rateLimits"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return nil
		}
		if ws := usage.CodexWindows(p.RateLimits); len(ws) > 0 {
			return []agent.Update{{Thread: &agent.ThreadDelta{Usage: ws}}}
		}
		return nil
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage json.RawMessage `json:"tokenUsage"`
		}
		var u struct {
			Last struct {
				TotalTokens int `json:"totalTokens"`
			} `json:"last"`
			Window *int `json:"modelContextWindow"`
		}
		if json.Unmarshal(m.Params, &p) != nil || json.Unmarshal(p.TokenUsage, &u) != nil {
			return nil
		}
		if s.turnOpen {
			s.usage = p.TokenUsage
		}
		d := &agent.ThreadDelta{ContextTokens: &u.Last.TotalTokens}
		if u.Window != nil && *u.Window > 0 {
			d.ContextWindow = u.Window
		}
		return []agent.Update{{Thread: d}}
	case "error":
		var p struct {
			Error     wireError `json:"error"`
			WillRetry bool      `json:"willRetry"`
			TurnID    string    `json:"turnId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !s.inTurn(p.TurnID) {
			return nil
		}
		f := failureOf(&p.Error)
		if !p.WillRetry {
			// Final: turn/completed follows with status failed and ends the
			// turn, once. This is kept in case that line carries no error.
			s.failure = f
			return nil
		}
		// one retry row per turn, kept open until the turn ends so it can
		// never be left spinning
		e := agent.ErrorItem{Class: f.Class, Message: f.Message, Retry: &agent.Retry{}}
		it, ok := s.items["retry"]
		if !ok {
			it = s.item(s.id("retry", s.turnMsg), pos(line.Seq, 0), agent.ItemError, agent.ItemRunning, e, line.Time)
			s.items["retry"] = it
		} else {
			it.Payload, it.UpdatedAt = mustJSON(e), line.Time
		}
		return []agent.Update{itemUpdate(it)}
	case "turn/completed":
		var p struct {
			Turn wireTurn `json:"turn"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !s.inTurn(p.Turn.ID) {
			return nil // no turn of ours is open, or it is about another one
		}
		switch p.Turn.Status {
		case "completed":
			return s.finishTurn(line, agent.RunCompleted, nil)
		case "interrupted":
			return s.finishTurn(line, agent.RunInterrupted, nil)
		}
		f := s.failure
		switch {
		case p.Turn.Error != nil && p.Turn.Error.Message != "":
			f = failureOf(p.Turn.Error)
		case f == nil:
			f = &agent.Failure{Class: agent.FailUnknown, Message: "the turn ended with status " + p.Turn.Status}
		}
		return s.finishTurn(line, agent.RunFailed, f)
	case "serverRequest/resolved":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !hasID(p.RequestID) {
			return nil
		}
		req := s.requests[nativeKey(p.RequestID)]
		if req == nil {
			return nil // answered and resolved already
		}
		// Codex closed the request. If our answer is logged, this proves it
		// arrived; otherwise Codex withdrew it.
		if in, ok := s.intents["resp:"+req.ID]; ok && in.proc == s.proc {
			delete(s.intents, "resp:"+req.ID)
			return s.applyWritten(line, "resp:"+req.ID, in.m)
		}
		return s.withdraw(line, req.NativeID)
	}
	// Everything else (MCP start-up, thread and account status, rate limits,
	// warnings, diffs) is ignored, never an error.
	return nil
}

// inTurn reports whether a line that names turn id is about the open turn.
func (s *session) inTurn(id string) bool {
	return s.turnOpen && (id == "" || s.turnID == "" || id == s.turnID)
}

func (s *session) block(line runner.Line, nativeID, typ string) *block {
	b := s.blocks[nativeID]
	if b == nil {
		b = &block{itemID: s.id("item", nativeID), typ: typ, pos: pos(line.Seq, 0)}
		s.blocks[nativeID] = b
	}
	return b
}

// failureOf turns Codex's error into a Failure. The message of an API error
// is itself JSON ({"type":"error","status":400,"error":{"message":...}}):
// the inner message is what a person can read.
func failureOf(e *wireError) *agent.Failure {
	f := &agent.Failure{Class: agent.FailAPI, Message: e.Message}
	var inner struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(e.Message), &inner) == nil && inner.Error.Message != "" {
		f.Message = inner.Error.Message
	}
	var info string
	if json.Unmarshal(e.Info, &info) == nil && info == "usageLimitExceeded" {
		f.Class = agent.FailUsageLimit
	}
	if f.Message == "" {
		f.Class, f.Message = agent.FailUnknown, "the agent reported an error without a message"
	}
	return f
}

// ---- items ----

func itemStatus(native string, done bool) agent.ItemStatus {
	switch native {
	case "failed":
		return agent.ItemFailed
	case "declined":
		return agent.ItemCancelled
	case "completed":
		return agent.ItemCompleted
	}
	if done {
		return agent.ItemCompleted
	}
	return agent.ItemRunning
}

// applyItem maps item/started and item/completed. Codex's own copy of the
// person's message is not stored: the hub stored the message itself.
func (s *session) applyItem(line runner.Line, it wireItem, raw json.RawMessage, done bool) []agent.Update {
	switch it.Type {
	case "userMessage":
		return nil
	case "agentMessage", "reasoning":
		typ := agent.ItemAssistantMessage
		if it.Type == "reasoning" {
			typ = agent.ItemReasoning
		}
		b := s.block(line, it.ID, typ)
		if !done {
			return nil // its text arrives in deltas; Flush hands it out
		}
		delete(s.blocks, it.ID)
		var out *agent.Item
		if typ == agent.ItemAssistantMessage {
			out = s.item(b.itemID, b.pos, typ, agent.ItemCompleted, agent.AssistantMessage{Text: it.Text}, line.Time)
			s.lastText = out
		} else {
			text := strings.Join(it.Summary, "\n\n")
			if strings.TrimSpace(text) == "" {
				text = strings.Join(it.Content, "\n\n")
			}
			if strings.TrimSpace(text) == "" {
				text = b.text.String()
			}
			if strings.TrimSpace(text) == "" {
				return nil // reasoning the agent did not disclose: nothing to show
			}
			out = s.item(b.itemID, b.pos, typ, agent.ItemCompleted, agent.Reasoning{Text: text}, line.Time)
		}
		out.CompletedAt = line.Time
		return []agent.Update{itemUpdate(out)}
	case "commandExecution":
		c := agent.Command{Input: it.Command}
		if done {
			if it.AggregatedOutput != nil {
				c.OutputBytes = int64(len(*it.AggregatedOutput))
				c.Output, c.Truncated = tail(*it.AggregatedOutput, maxStoredOutput)
			}
			c.ExitCode = it.ExitCode
		}
		return []agent.Update{s.upsert(line, it.ID, 0, agent.ItemCommand, itemStatus(it.Status, done), c, done)}
	case "fileChange":
		var out []agent.Update
		for i, ch := range it.Changes {
			fc := agent.FileChange{Path: ch.Path, Kind: "edit"}
			switch ch.Kind.Type {
			case "add":
				fc.Kind = "create"
			case "delete":
				fc.Kind = "delete"
			}
			fc.Additions, fc.Deletions = diffStat(fc.Kind, ch.Diff)
			if len(ch.Diff) <= maxStoredOutput {
				fc.Diff = ch.Diff
			}
			out = append(out, s.upsert(line, fmt.Sprintf("%s#%d", it.ID, i), i, agent.ItemFileChange, itemStatus(it.Status, done), fc, done))
		}
		return out
	case "mcpToolCall":
		t := agent.Tool{Name: it.Tool, Server: it.Server, Input: it.Arguments}
		if t.Name == "" {
			t.Name = it.Type
		}
		if done {
			res := it.Result
			if hasID(it.Error) {
				res, t.Failed = it.Error, true
			}
			var blobs []agent.Blob
			if hasID(res) {
				text, images, ok := mcpResult(res)
				if !ok {
					text = string(res)
				}
				t.Output, _ = tail(text, maxStoredOutput)
				// Pictures in the result (a screenshot) are cut out: the
				// item names them, the bytes go to the hub's media store.
				t.Images, blobs, t.ImagesOmitted = agent.ToolImages(s.thread.ID, s.id("item", it.ID), images)
			}
			st := itemStatus(it.Status, done)
			t.Failed = t.Failed || st == agent.ItemFailed
			u := s.upsert(line, it.ID, 0, agent.ItemTool, st, t, done)
			u.Blobs = blobs
			return []agent.Update{u}
		}
		st := itemStatus(it.Status, done)
		t.Failed = t.Failed || st == agent.ItemFailed
		return []agent.Update{s.upsert(line, it.ID, 0, agent.ItemTool, st, t, done)}
	}
	// any other kind of item (a web search, an image view, ...) is shown as a
	// tool named after its type
	t := agent.Tool{Name: it.Type}
	if len(raw) <= 64<<10 {
		t.Input = raw
	}
	st := itemStatus(it.Status, done)
	t.Failed = st == agent.ItemFailed
	return []agent.Update{s.upsert(line, it.ID, 0, agent.ItemTool, st, t, done)}
}

// mcpResult reads an MCP tool result ({"content":[...]}): its text blocks
// joined, and its base64 images ({"type":"image","data":...,"mimeType":...}).
// ok is false when the result has no content list.
func mcpResult(raw json.RawMessage) (text string, images []string, ok bool) {
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Data string `json:"data"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Content == nil {
		return "", nil, false
	}
	var parts []string
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "image":
			if c.Data != "" {
				images = append(images, c.Data)
			}
		}
	}
	return strings.Join(parts, "\n"), images, true
}

// upsert creates or updates the open item with this key. An item keeps the
// position and start time of the line that first produced it.
func (s *session) upsert(line runner.Line, key string, n int, typ string, status agent.ItemStatus, payload any, done bool) agent.Update {
	it, ok := s.items[key]
	if !ok {
		it = s.item(s.id("item", key), pos(line.Seq, n), typ, status, payload, line.Time)
		s.items[key] = it
	}
	if status == agent.ItemRunning && it.Status == agent.ItemWaiting {
		status = agent.ItemWaiting // a repeated start does not hide a pending approval
	}
	it.Status, it.Payload, it.UpdatedAt = status, mustJSON(payload), line.Time
	if done {
		it.CompletedAt = line.Time
		delete(s.items, key)
	}
	return itemUpdate(it)
}

// diffStat counts the lines a change adds and removes. A new or deleted
// file's "diff" is its content; an edit's is a unified diff.
func diffStat(kind, diff string) (add, del int) {
	if diff == "" {
		return 0, 0
	}
	lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	switch kind {
	case "create":
		return len(lines), 0
	case "delete":
		return 0, len(lines)
	}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			add++
		case strings.HasPrefix(l, "-"):
			del++
		}
	}
	return add, del
}

// itemsOf returns the open items of one Codex item id: the item itself, or
// the files of a change, in order.
func (s *session) itemsOf(nativeID string) []*agent.Item {
	if nativeID == "" {
		return nil
	}
	var out []*agent.Item
	if it := s.items[nativeID]; it != nil {
		out = append(out, it)
	}
	for key, it := range s.items {
		if strings.HasPrefix(key, nativeID+"#") {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pos < out[j].Pos })
	return out
}

// ---- requests of Codex ----

// applyServerRequest turns a request of Codex's into a request row and the
// card that shows it. Command and file-change approvals can be allowed, for
// the one action shown. Every other request, of a kind this driver does not
// know, is shown too, so that it is answered and Codex does not hang, but it
// can only be declined.
func (s *session) applyServerRequest(line runner.Line, m rpc) []agent.Update {
	if s.retired != "" {
		return nil // approvals are disabled for this process; it is being stopped
	}
	native := nativeKey(m.ID)
	sig := m.Method + "\n" + string(m.Params)
	if old, live := s.requests[native]; live {
		if s.asks[old.ID].sig == sig {
			return nil // the same request again: one card, one answer
		}
		// A different request under an id that is still open. Codex matches
		// answers by that id, so from here on an answer meant for one request
		// could be taken for another. Fail closed for the whole process:
		// close every request it has open, accept no new one (not even this),
		// and report the process as one that must be retired.
		natives := make([]string, 0, len(s.requests))
		for n := range s.requests {
			natives = append(natives, n)
		}
		sort.Strings(natives)
		var out []agent.Update
		for _, n := range natives {
			out = append(out, s.withdraw(line, n)...)
		}
		s.retired = "the agent reused a request id that was still open"
		note := s.item(s.id("fatal", fmt.Sprint(line.Seq)), pos(line.Seq, 91), agent.ItemError, agent.ItemFailed,
			agent.ErrorItem{Class: agent.FailUnknown, Message: "The agent broke the approval protocol. Its process is being stopped; send a message to continue in a new one."}, line.Time)
		note.CompletedAt = line.Time
		return append(out, itemUpdate(note), agent.Update{Fatal: &agent.FatalOutcome{Proc: s.proc, Reason: s.retired}})
	}
	var p struct {
		ItemID    string            `json:"itemId"`
		Command   string            `json:"command"`
		Cwd       string            `json:"cwd"`
		Reason    string            `json:"reason"`
		Decisions []json.RawMessage `json:"availableDecisions"`
	}
	_ = json.Unmarshal(m.Params, &p)
	q := ask{raw: append(json.RawMessage(nil), m.ID...), method: m.Method, sig: sig, item: p.ItemID}
	for _, d := range p.Decisions {
		// a decision is a string, or an object for one that carries a rule
		// change; only the plain ones are read, and only "accept" is ever sent
		var name string
		if json.Unmarshal(d, &name) != nil {
			name = "(other)"
		}
		q.decisions = append(q.decisions, name)
		q.accept = q.accept || name == "accept"
	}
	a := agent.Approval{Kind: agent.ReqTool, Reason: p.Reason}
	switch m.Method {
	case "item/commandExecution/requestApproval":
		q.known = true
		a.Kind, a.Title, a.Detail = agent.ReqCommand, "Run a command", p.Command
		a.Input = mustJSON(map[string]string{"command": p.Command, "cwd": p.Cwd})
	case "item/fileChange/requestApproval":
		q.known = true
		a.Kind, a.Title = agent.ReqFileChange, "Change a file"
		var paths []string
		for _, it := range s.itemsOf(p.ItemID) {
			var fc agent.FileChange
			if json.Unmarshal(it.Payload, &fc) == nil && fc.Path != "" {
				paths = append(paths, fc.Path)
			}
		}
		a.Detail = strings.Join(paths, "\n")
	default:
		a.Title = "The agent asked for something Papaya cannot answer yet"
		a.Detail, a.ToolName = m.Method, m.Method
	}
	if q.known && (q.decisions == nil || q.accept) {
		a.Options = append(a.Options, agent.ApprovalOption{ID: agent.DecideAllow, Label: "Allow"})
	}
	a.Options = append(a.Options, agent.ApprovalOption{ID: agent.DecideDeny, Label: "Deny"})
	// The line's sequence makes the ids unique even when a later process of
	// this thread reuses the same native request id.
	label := strings.Trim(native, `"`)
	req := &agent.Request{
		ID: s.id("req", fmt.Sprint(line.Seq), label), ThreadID: s.thread.ID, NativeID: native,
		Kind: a.Kind, Status: agent.ReqPending, CreatedAt: line.Time, Proc: s.proc,
	}
	a.RequestID = req.ID
	req.Payload = mustJSON(a)
	card := s.item(s.id("approval", fmt.Sprint(line.Seq), label), pos(line.Seq, 0), agent.ItemApproval, agent.ItemWaiting, a, line.Time)
	req.ItemID = card.ID
	s.requests[native], s.reqItem[native] = req, card
	s.byID[req.ID], s.asks[req.ID] = req, q
	rc := *req
	out := []agent.Update{{Request: &rc}, itemUpdate(card)}
	for _, it := range s.itemsOf(p.ItemID) {
		it.Status, it.UpdatedAt = agent.ItemWaiting, line.Time
		out = append(out, itemUpdate(it))
	}
	if s.turnOpen {
		out = append(out, agent.Update{Run: &agent.RunUpdate{Status: agent.RunWaiting}})
	}
	return out
}

// resolve records the answer the hub sent for a request.
func (s *session) resolve(line runner.Line, req *agent.Request, m rpc) []agent.Update {
	var res struct {
		Decision string `json:"decision"`
	}
	_ = json.Unmarshal(m.Result, &res)
	decision := agent.DecideDeny
	switch {
	case m.Error != nil:
	case res.Decision == "accept":
		decision = agent.DecideAllow
	case res.Decision == "cancel":
		decision = agent.DecideCancel
	}
	q := s.asks[req.ID]
	req.Status, req.ResolvedAt = agent.ReqResolved, line.Time
	req.Answer = mustJSON(agent.Response{Decision: decision})
	rc := *req
	out := []agent.Update{{Request: &rc}}
	if card := s.reqItem[req.NativeID]; card != nil {
		card.Status, card.CompletedAt, card.UpdatedAt = agent.ItemCompleted, line.Time, line.Time
		var a agent.Approval
		_ = json.Unmarshal(card.Payload, &a)
		a.Decision = decision
		card.Payload = mustJSON(a)
		out = append(out, itemUpdate(card))
	}
	if decision == agent.DecideAllow {
		for _, it := range s.itemsOf(q.item) {
			if it.Status == agent.ItemWaiting {
				it.Status, it.UpdatedAt = agent.ItemRunning, line.Time
				out = append(out, itemUpdate(it))
			}
		}
	}
	s.forget(req)
	if s.turnOpen {
		out = append(out, agent.Update{Run: &agent.RunUpdate{Status: agent.RunRunning}})
	}
	return out
}

func (s *session) forget(req *agent.Request) {
	delete(s.requests, req.NativeID)
	delete(s.reqItem, req.NativeID)
	delete(s.asks, req.ID)
	delete(s.byID, req.ID)
}

// withdraw closes the pending request with this native id, if there is one.
func (s *session) withdraw(line runner.Line, native string) []agent.Update {
	req, ok := s.requests[native]
	if !ok {
		return nil
	}
	req.Status = agent.ReqCancelled
	out := []agent.Update{{RequestCancelled: req.ID}}
	if card := s.reqItem[native]; card != nil {
		card.Status, card.CompletedAt, card.UpdatedAt = agent.ItemCancelled, line.Time, line.Time
		out = append(out, itemUpdate(card))
	}
	s.forget(req)
	return out
}

// ---- the end of a turn ----

// settleOpen closes everything a turn left open, so no row spins forever.
func (s *session) settleOpen(line runner.Line, status agent.ItemStatus) []agent.Update {
	var out []agent.Update
	for key, it := range s.items {
		it.Status, it.CompletedAt, it.UpdatedAt = status, line.Time, line.Time
		out = append(out, itemUpdate(it))
		delete(s.items, key)
	}
	for native := range s.requests {
		out = append(out, s.withdraw(line, native)...)
	}
	sortUpdates(out)
	return out
}

// finishTurn ends the open turn, once.
func (s *session) finishTurn(line runner.Line, status agent.RunStatus, f *agent.Failure) []agent.Update {
	settle := agent.ItemCompleted
	switch status {
	case agent.RunInterrupted:
		settle = agent.ItemInterrupted
	case agent.RunFailed:
		settle = agent.ItemFailed
	}
	out := s.settleOpen(line, settle)
	end := &agent.TurnEnd{Status: status, Failure: f, Usage: s.usage}
	if s.lastText != nil {
		var a agent.AssistantMessage
		_ = json.Unmarshal(s.lastText.Payload, &a)
		end.Result = a.Text
		if status == agent.RunCompleted {
			a.Final = true
			s.lastText.Payload, s.lastText.UpdatedAt = mustJSON(a), line.Time
			out = append(out, itemUpdate(s.lastText))
		}
	}
	s.endTurn()
	return append(out, agent.Update{TurnEnd: end})
}

func parseCodexModels(raw json.RawMessage) []agent.ModelOption {
	var res struct {
		Data []struct {
			ID          string `json:"id"`
			Model       string `json:"model"`
			DisplayName string `json:"displayName"`
			Hidden      bool   `json:"hidden"`
			Visibility  string `json:"visibility"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	var out []agent.ModelOption
	for _, m := range res.Data {
		if m.Hidden || (m.Visibility != "" && m.Visibility != "list") {
			continue
		}
		id := m.Model
		if id == "" {
			id = m.ID
		}
		if id == "" {
			continue
		}
		lbl := m.DisplayName
		if lbl == "" {
			lbl = id
		}
		out = append(out, agent.ModelOption{ID: id, Label: lbl, Provider: "openai"})
	}
	return out
}

// sortUpdates orders updates by position so output never depends on map
// iteration order: items first, then cancelled requests by id.
func sortUpdates(u []agent.Update) {
	key := func(x agent.Update) (int64, string) {
		if x.Item != nil {
			return x.Item.Pos, x.Item.ID
		}
		return 1<<62 - 1, x.RequestCancelled
	}
	sort.SliceStable(u, func(i, j int) bool {
		ap, ai := key(u[i])
		bp, bi := key(u[j])
		return ap < bp || (ap == bp && ai < bi)
	})
}
