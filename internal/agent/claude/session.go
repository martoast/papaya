package claude

import (
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/martoast/papaya/internal/usage"
	"slices"
	"sort"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// session turns one thread's runner lines into updates. It holds only what is
// needed to interpret the next line: open blocks, open tools, the active turn.
//
// Apply is deterministic. Feeding the same lines in the same order always
// produces the same updates with the same ids, which is what makes replaying a
// runner log after a crash safe (docs/chat/03-data-model.md section 3.6).
type session struct {
	thread agent.Thread
	w      agent.Writer
	proc   string // the running agent process instance, from the runner's start event
	// retired is set when this process broke the protocol in a way that makes
	// approvals unsafe. No request of it is accepted or answered again; only a
	// new process clears it.
	retired string

	// hub lines logged but not yet reported written, by write id: the hub's
	// intent. Effects are applied at the runner's "written" event (12 R1).
	intents map[string]intent

	// the turn in progress
	turnUUID     string            // uuid of the user message that opened it
	turnOpen     bool              // a turn is running
	interrupting bool              // the agent confirmed an interrupt issued during this turn
	interruptFor map[string]string // our interrupt request id -> the turn it was issued in
	steers       map[string]bool   // steer uuids sent and not yet started
	lastText     *agent.Item       // newest assistant text item of the turn
	phaseSent    bool
	// the context the agent's newest model call of its own carried, and
	// that call's model: reported at the turn's end (rotation reads it)
	ctxTokens int
	ctxModel  string

	// Turns the agent begins by itself (docs/chat/progress/agent-turns.md).
	// The agent runs a turn of its own after one of its background tasks
	// finishes, with no message of ours: its system/init names no message
	// and its result carries an origin and no user_message_uuid.
	turnSelf bool   // the open turn is one the agent began by itself
	selfInit bool   // the agent's last system/init named no message, and no turn has taken it
	notified bool   // a background task reported its end while no turn was open
	sawTurn  bool   // a turn has run in this process
	queued   string // a message of ours delivered while the agent's own turn ran: its turn opens when that one ends

	// streaming blocks of the message being streamed, by block index
	msgID    string
	msgBlock map[int]*block
	textN    map[string]int // message id -> text/thinking blocks started
	doneN    map[string]int // message id -> text/thinking blocks finalized

	tools    map[string]*agent.Item          // tool_use id -> its item
	requests map[string]*agent.Request       // agent request id -> request (this process only)
	byID     map[string]*agent.Request       // stored request id -> request
	reqItem  map[string]*agent.Item          // agent request id -> approval/question/plan item
	pending  map[string]string               // our control request id -> subtype
	roster   map[string]agent.BackgroundTask // what runs in the background: one source for the display, idleness and watches
	wfAgents map[string]map[int]string       // a workflow's agents' states, by task and index
	reqInput map[string]canUseTool           // agent request id -> what it asked, for the answer
}

// intent is a hub line that is logged but not yet known to be delivered.
type intent struct {
	m    wireLine
	proc string // the process it was addressed to
	seq  int64  // its place in the log, for delivery in order
}

type block struct {
	itemID string
	typ    string
	pos    int64
	text   strings.Builder
	dirty  bool
}

func newSession(t agent.Thread, w agent.Writer) *session {
	return &session{
		thread: t, w: w,
		steers: map[string]bool{}, msgBlock: map[int]*block{},
		textN: map[string]int{}, doneN: map[string]int{},
		tools: map[string]*agent.Item{}, requests: map[string]*agent.Request{},
		reqItem: map[string]*agent.Item{}, pending: map[string]string{}, roster: map[string]agent.BackgroundTask{},
		reqInput: map[string]canUseTool{}, byID: map[string]*agent.Request{},
		intents: map[string]intent{}, interruptFor: map[string]string{},
	}
}

// wireBgTask is one entry of system/background_tasks_changed.
type wireBgTask struct {
	TaskID      string `json:"task_id"`
	TaskType    string `json:"task_type"`
	Description string `json:"description"`
	StartTime   int64  `json:"start_time"`
}

// wireWfProgress is one entry of a workflow's workflow_progress: an agent's
// state ("start", "done", …) by its index in the workflow.
type wireWfProgress struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	State string `json:"state"`
}

// taskWorkflow is Claude Code's task type of a Workflow script. It runs in
// the background but is not marked is_backgrounded (that is set only for
// agents and shells), so it is recognised by its type.
const taskWorkflow = "local_workflow"

// ---- wire shapes (only the fields we read; everything else is ignored) ----

type wireLine struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	UUID      string          `json:"uuid"`
	SessionID string          `json:"session_id"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Response  json.RawMessage `json:"response"`
	Event     json.RawMessage `json:"event"`
	Message   json.RawMessage `json:"message"`
	Priority  string          `json:"priority"`

	// command_lifecycle
	CommandUUID string `json:"command_uuid"`
	State       string `json:"state"`

	// system/init, system/status
	Model          string   `json:"model"`
	PermissionMode string   `json:"permissionMode"`
	Version        string   `json:"claude_code_version"`
	SlashCommands  []string `json:"slash_commands"`
	Status         *string  `json:"status"`

	// system/compact_boundary
	CompactMetadata *struct {
		Trigger   string `json:"trigger"`
		PreTokens int    `json:"pre_tokens"`
	} `json:"compact_metadata"`

	// system/api_retry
	Attempt      int    `json:"attempt"`
	MaxRetries   int    `json:"max_retries"`
	RetryDelayMs int64  `json:"retry_delay_ms"`
	Error        string `json:"error"`

	// system/task_*
	TaskID         string          `json:"task_id"`
	ToolUseID      string          `json:"tool_use_id"`
	IsBackgrounded bool            `json:"is_backgrounded"`
	TaskType       string          `json:"task_type"`
	Description    string          `json:"description"`
	Summary        string          `json:"summary"`
	Patch          json.RawMessage `json:"patch"`
	Tasks          []wireBgTask    `json:"tasks"`
	// a workflow's (task_type local_workflow): its name, and its agents'
	// states as they change
	WorkflowName     string           `json:"workflow_name"`
	WorkflowProgress []wireWfProgress `json:"workflow_progress"`

	// result
	UserMessageUUID string          `json:"user_message_uuid"`
	IsError         bool            `json:"is_error"`
	Result          string          `json:"result"`
	Usage           json.RawMessage `json:"usage"`
	Errors          []string        `json:"errors"`
	// per model: only the context window is read
	ModelUsage map[string]struct {
		ContextWindow int `json:"contextWindow"`
	} `json:"modelUsage"`

	// result of a turn the agent began by itself: {"kind": ...}; kept raw so
	// that a line with another shape here is still read
	Origin json.RawMessage `json:"origin"`

	// system/init: the messages the turn carries (none for a turn the agent
	// began by itself); raw for the same reason
	UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`

	// set on the output of a subagent
	ParentToolUseID string `json:"parent_tool_use_id"`

	// rate_limit_event
	RateLimitInfo json.RawMessage `json:"rate_limit_info"`

	// user (tool results)
	ToolUseResult json.RawMessage `json:"tool_use_result"`
}

type wireMessage struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
	Usage   *wireUsage      `json:"usage"`
}

// wireUsage is one model call's token use; its input and cache counts
// together are the context the call carried.
type wireUsage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokens             int `json:"output_tokens"`
}

func (u wireUsage) context() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens + u.OutputTokens
}

type wireBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type wireEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID string `json:"id"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
	} `json:"content_block"`
	Delta *struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"delta"`
}

// pos places an item in the timeline: the log line that first produced it,
// times 100, plus a counter within that line. It never moves afterwards.
func pos(seq int64, n int) int64 { return seq*100 + int64(n) }

// mustJSON encodes a payload or a line this package built itself. Every value
// passed to it is one of this package's own structs or maps of plain values, so
// encoding cannot fail. Should it ever, the result is a JSON object that says
// so, which the reader of the item or the agent will reject visibly, rather
// than a panic that would take the hub down or an empty value that would hide
// the fault.
func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"encodingError": err.Error()})
	}
	return b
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

// Apply feeds one runner log line.
func (s *session) Apply(line runner.Line) ([]agent.Update, error) {
	if line.Src == runner.SrcRunner {
		return s.applyRunner(line)
	}
	// Agent and hub lines are about one process. A line that names no process,
	// or names another than the running one, changes nothing: the output or
	// intent of a process that has been replaced, or of an unknown one, must
	// never be attributed to the running process.
	if line.Proc == "" || line.Proc != s.proc {
		return nil, nil
	}
	var m wireLine
	if err := json.Unmarshal(line.Line, &m); err != nil {
		return nil, nil // not ours to interpret; the log keeps it
	}
	if line.Src == runner.SrcHub {
		return s.applyHub(line, m), nil
	}
	// The result of a turn the agent began by itself, when no turn of its own
	// is open: the turn produced nothing (a system/init and then the result),
	// or it ran ahead of a message of ours whose turn is open and goes on. It
	// ends nothing here.
	if m.Type == "result" && selfResult(m) && !s.turnSelf {
		s.selfInit = false
		return nil, nil
	}
	var pre []agent.Update
	if !s.turnOpen && s.selfInit && opensTurn(m) && !s.messagePending() {
		pre = s.openSelf(line)
	}
	// The runner logs in causal order. Should a log ever not be (a runner bug,
	// a damaged file), deliverPresupposed reconciles what the agent line proves
	// and leaves out what cannot be placed.
	if len(s.intents) > 0 || (m.Type == "result" && !s.turnOpen) {
		var skip bool
		if pre, skip = s.deliverPresupposed(line, m); skip {
			return pre, nil
		}
	}
	ups, err := s.applyAgent(line, m)
	return append(pre, ups...), err
}

// selfResult reports whether a result ends a turn the agent began by itself:
// it names an origin and no message.
func selfResult(m wireLine) bool {
	if m.UserMessageUUID != "" {
		return false
	}
	var o struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(m.Origin, &o) == nil && o.Kind != ""
}

// opensTurn reports whether an agent line is the agent's own work, the kind
// of line that shows a turn is running: a request to the model, its output,
// a tool's result, a permission request. A subagent's output is not: a
// background subagent works on while no turn runs.
func opensTurn(m wireLine) bool {
	switch m.Type {
	case "assistant", "stream_event", "user":
		return m.ParentToolUseID == ""
	case "control_request":
		var r struct {
			Subtype string `json:"subtype"`
		}
		return json.Unmarshal(m.Request, &r) == nil && r.Subtype == "can_use_tool"
	case "system":
		return m.Subtype == "status" && m.Status != nil && *m.Status == "requesting"
	}
	return false
}

// messagePending reports whether a message of ours is logged for this
// process and not yet known to be delivered: output may then be its turn's.
func (s *session) messagePending() bool {
	for _, in := range s.intents {
		if in.m.Type == "user" && in.proc == s.proc {
			return true
		}
	}
	return false
}

// openSelf opens a turn the agent began by itself, announced by a
// system/init that named no message and now shown by its first work. The
// turn's id is made from the line, so a replay gives it the same one.
func (s *session) openSelf(line runner.Line) []agent.Update {
	cause, text := agent.AgentTurnSelf, "The agent carried on by itself."
	switch {
	case s.notified:
		cause, text = agent.AgentTurnTask, "A background task finished, and the agent carried on by itself."
	case !s.sawTurn:
		cause, text = agent.AgentTurnResume, "The agent resumed by itself, without a new message."
	}
	s.turnUUID, s.turnOpen, s.turnSelf, s.interrupting, s.lastText = "agent:"+fmt.Sprint(line.Seq), true, true, false, nil
	s.selfInit, s.notified, s.sawTurn = false, false, true
	// just before anything this line itself produces
	it := s.item(s.id("agentturn", fmt.Sprint(line.Seq)), pos(line.Seq, 0)-1, agent.ItemNotice, agent.ItemCompleted,
		agent.Notice{Level: "info", Text: text, Cause: cause}, line.Time)
	it.CompletedAt = line.Time
	return []agent.Update{{AgentTurn: &agent.AgentTurn{Cause: cause, ItemID: it.ID}}, itemUpdate(it)}
}

func (s *session) applyAgent(line runner.Line, m wireLine) ([]agent.Update, error) {
	switch m.Type {
	case "system":
		return s.applySystem(line, m), nil
	case "command_lifecycle":
		return s.applyLifecycle(m), nil
	case "stream_event":
		return s.applyStream(line, m), nil
	case "assistant":
		return s.applyAssistant(line, m), nil
	case "user":
		return s.applyToolResults(line, m), nil
	case "control_request":
		return s.applyControlRequest(line, m), nil
	case "control_cancel_request":
		return s.applyCancel(line, m), nil
	case "control_response":
		return s.applyControlResponse(m), nil
	case "result":
		return s.applyResult(line, m), nil
	case "rate_limit_event":
		return []agent.Update{{Thread: &agent.ThreadDelta{Limits: m.RateLimitInfo, Usage: usage.ClaudeEventWindows(m.RateLimitInfo)}}}, nil
	}
	return nil, nil // unknown types are ignored, never an error
}

// applyRunner handles the runner's own records: process start and exit, and
// the delivery of hub lines.
func (s *session) applyRunner(line runner.Line) ([]agent.Update, error) {
	var ev runner.Event
	if err := json.Unmarshal(line.Line, &ev); err != nil {
		return nil, nil
	}
	// A runner record must say which process it is about. The typed event
	// carries that identity itself; the envelope's Proc, when the runner also
	// sets it, must agree. Malformed and conflicting records change nothing.
	if ev.Proc == "" || (line.Proc != "" && line.Proc != ev.Proc) {
		return nil, nil
	}
	switch ev.Event {
	case runner.EventStart:
		if ev.Proc == s.proc {
			return nil, nil // a repeated record
		}
		// A new process while state of an earlier one is still held means its
		// exit record was never seen. Settle it as an exit first: nothing of
		// the old process may be carried into the new one.
		var out []agent.Update
		if s.proc != "" {
			out = s.applyExit(line, runner.Event{Event: runner.EventExit, Proc: s.proc, Reason: "replaced"})
		}
		s.proc = ev.Proc
		return out, nil
	case runner.EventWritten:
		in, ok := s.intents[ev.ID]
		if !ok || ev.Proc != s.proc || in.proc != s.proc {
			return nil, nil // unknown, already delivered, or for a process that is gone
		}
		delete(s.intents, ev.ID)
		return s.applyWritten(line, ev.ID, in.m), nil
	case runner.EventWriteFailed:
		if in, ok := s.intents[ev.ID]; ok && ev.Proc == s.proc && in.proc == s.proc {
			delete(s.intents, ev.ID) // never reached the agent; the exit that follows settles the rest
		}
	case runner.EventExit:
		if ev.Proc != s.proc {
			return nil, nil // about an earlier or unknown process: the running one is untouched
		}
		return s.applyExit(line, ev), nil
	}
	return nil, nil
}

// deliverPresupposed handles a log that is not in causal order. The runner
// guarantees that order, so this is a defence, and a strict one: a hub line is
// treated as delivered only when the agent line carries proof that this exact
// line was received.
//
//   - a delivery receipt or a result that names a message uuid proves that
//     message was received;
//   - a tool result for the tool a pending request was about proves that
//     request's answer was received.
//
// Nothing else is inferred. A result does not prove that an answer logged
// during the turn arrived (the turn may have ended by cancellation or
// failure), and ordinary output proves nothing about a particular message.
// An agent line that cannot be placed is ignored and noted.
func (s *session) deliverPresupposed(line runner.Line, m wireLine) ([]agent.Update, bool) {
	var ids []string
	proven := func(match func(id string, in intent) bool) {
		for id, in := range s.intents {
			if in.proc == s.proc && match(id, in) {
				ids = append(ids, id)
			}
		}
	}
	switch m.Type {
	case "command_lifecycle":
		proven(func(_ string, in intent) bool { return in.m.Type == "user" && in.m.UUID == m.CommandUUID })
	case "result":
		if m.UserMessageUUID != "" {
			proven(func(_ string, in intent) bool { return in.m.Type == "user" && in.m.UUID == m.UserMessageUUID })
		}
	case "user":
		var msg wireMessage
		var blocks []wireBlock
		if json.Unmarshal(m.Message, &msg) == nil && json.Unmarshal(msg.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type != "tool_result" {
					continue
				}
				for _, req := range s.requests {
					if asked, ok := s.reqInput[req.ID]; ok && asked.ToolUseID == b.ToolUseID {
						want := "resp:" + req.ID
						proven(func(id string, _ intent) bool { return id == want })
					}
				}
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool { return s.intents[ids[i]].seq < s.intents[ids[j]].seq })
	var out []agent.Update
	for _, id := range ids {
		in := s.intents[id]
		delete(s.intents, id)
		out = append(out, s.applyWritten(line, id, in.m)...)
	}
	// A result with no turn open, and no proof of which message it ends, cannot
	// be placed: applying it would end a turn that was never opened.
	quarantine := m.Type == "result" && !s.turnOpen
	if len(ids) == 0 && !quarantine {
		return nil, false
	}
	text := "The log reached Papaya out of order here; nothing was lost."
	if quarantine {
		text = "The agent reported the end of a turn that matches no message here, so it was left out. If an answer seems to be missing, ask the agent to repeat it."
	}
	note := s.item(s.id("order", fmt.Sprint(line.Seq)), pos(line.Seq, 90), agent.ItemNotice, agent.ItemCompleted,
		agent.Notice{Level: "warn", Text: text}, line.Time)
	note.CompletedAt = line.Time
	return append(out, itemUpdate(note)), quarantine
}

// applyExit closes everything that belonged to the process that ended, whether
// or not a turn was running: its requests can never be answered, and hub lines
// it never received will not be delivered to anyone.
func (s *session) applyExit(line runner.Line, ev runner.Event) []agent.Update {
	out := s.settleOpen(line, agent.ItemFailed)
	if s.turnOpen {
		f := &agent.Failure{Class: agent.FailAgentExit, Message: fmt.Sprintf("the agent exited (%s, code %d)", ev.Reason, ev.Code), Stderr: ev.Stderr}
		out = append(out, agent.Update{TurnEnd: &agent.TurnEnd{Status: agent.RunFailed, Failure: f, Self: s.turnSelf}})
	}
	s.endTurn()
	s.sawTurn = false
	s.intents = map[string]intent{}
	s.pending = map[string]string{}
	s.interruptFor = map[string]string{}
	s.wfAgents = nil // the process ended: none of its workflows' agents run (Sol)
	if len(s.roster) > 0 {
		s.roster = map[string]agent.BackgroundTask{}
		out = append(out, s.rosterUpdate()...) // the process ended: nothing of it runs
	}
	s.proc = ""
	s.retired = ""
	return out
}

// applyHub records what the hub asked the runner to send. A hub line is intent
// only: it is durably logged, but may never reach the agent. So nothing an
// agent would have seen is changed here. Two things are registered at once,
// because the agent can answer before the runner's "written" record is logged:
// the correlation of our control requests, and which turn an interrupt was
// issued in.
func (s *session) applyHub(line runner.Line, m wireLine) []agent.Update {
	if line.ID != "" {
		s.intents[line.ID] = intent{m: m, proc: s.proc, seq: line.Seq}
	}
	if m.Type == "control_request" {
		var r struct {
			Subtype string `json:"subtype"`
		}
		_ = json.Unmarshal(m.Request, &r)
		s.pending[m.RequestID] = r.Subtype
		if r.Subtype == "interrupt" && s.turnOpen {
			s.interruptFor[m.RequestID] = s.turnUUID
		}
	}
	return nil
}

// applyWritten applies a hub line's effect, now that the runner has reported
// it fully written to the agent's stdin.
func (s *session) applyWritten(line runner.Line, writeID string, m wireLine) []agent.Update {
	switch m.Type {
	case "user":
		if m.Priority == "next" && s.turnOpen {
			s.steers[m.UUID] = true
			return nil
		}
		switch {
		case !s.turnOpen:
			s.turnUUID, s.turnOpen, s.interrupting, s.lastText = m.UUID, true, false, nil
			s.selfInit, s.sawTurn = false, true
		case s.turnSelf && s.queued == "":
			// The agent takes it when its own turn ends (it reports it
			// queued); its turn opens then.
			s.queued = m.UUID
		}
	case "control_response":
		var env struct {
			RequestID string `json:"request_id"`
			Response  struct {
				Behavior     string            `json:"behavior"`
				Message      string            `json:"message"`
				Interrupt    bool              `json:"interrupt"`
				UpdatedInput json.RawMessage   `json:"updatedInput"`
				Permissions  []json.RawMessage `json:"updatedPermissions"`
			} `json:"response"`
		}
		if json.Unmarshal(m.Response, &env) != nil {
			return nil
		}
		// The answer is for the stored request its write id names, never for
		// "whatever request now carries that native id": the agent reuses its
		// ids, and an answer enqueued for one request must not resolve another.
		req, ok := s.byID[strings.TrimPrefix(writeID, "resp:")]
		if !ok || !strings.HasPrefix(writeID, "resp:") || req.NativeID != env.RequestID || s.requests[req.NativeID] != req {
			return nil
		}
		return s.resolve(line, req, env.Response.Behavior, env.Response.Message, env.Response.Interrupt, len(env.Response.Permissions) > 0, env.Response.UpdatedInput)
	}
	return nil
}

func (s *session) applySystem(line runner.Line, m wireLine) []agent.Update {
	switch m.Subtype {
	case "init":
		var named []string
		_ = json.Unmarshal(m.UserMessageUUIDs, &named)
		s.selfInit = len(named) == 0
		d := &agent.ThreadDelta{Commands: m.SlashCommands}
		if m.SessionID != "" {
			d.NativeSessionID = &m.SessionID
		}
		if m.Model != "" {
			d.Model = &m.Model
		}
		if pm := papayaMode(m.PermissionMode); pm != "" {
			d.PermMode = &pm
		}
		if m.Version != "" {
			d.AgentVersion = &m.Version
		}
		return []agent.Update{{Thread: d}}
	case "status":
		var out []agent.Update
		if pm := papayaMode(m.PermissionMode); pm != "" {
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{PermMode: &pm}})
		}
		if m.Status != nil && *m.Status == "requesting" && !s.phaseSent && s.turnOpen {
			s.phaseSent = true
			ph := agent.PhaseConnecting
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{Phase: &ph}})
		}
		return out
	case "compact_boundary":
		c := agent.Compaction{}
		if m.CompactMetadata != nil {
			c.BeforeTokens, c.Trigger = m.CompactMetadata.PreTokens, m.CompactMetadata.Trigger
		}
		it := s.item(s.id("compact", m.UUID), pos(line.Seq, 0), agent.ItemCompaction, agent.ItemCompleted, c, line.Time)
		it.CompletedAt = line.Time
		return []agent.Update{itemUpdate(it)}
	case "api_retry":
		e := agent.ErrorItem{Class: agent.FailAPI, Message: m.Error, Retry: &agent.Retry{Attempt: m.Attempt, Max: m.MaxRetries, DelayMs: m.RetryDelayMs}}
		if e.Message == "" {
			e.Message = "The request is being retried"
		}
		// one retry row per turn, kept open until the turn ends so it can never
		// be left spinning
		it, ok := s.tools["retry"]
		if !ok {
			it = s.item(s.id("retry", s.turnUUID), pos(line.Seq, 0), agent.ItemError, agent.ItemRunning, e, line.Time)
			s.tools["retry"] = it
		} else {
			it.Payload, it.UpdatedAt = mustJSON(e), line.Time
		}
		return []agent.Update{itemUpdate(it)}
	case "task_started":
		if m.IsBackgrounded || m.TaskType == taskWorkflow {
			return s.rosterAdd(line, m.TaskID, m.TaskType, m.ToolUseID, cmp.Or(m.WorkflowName, m.Description), 0)
		}
	case "task_updated":
		var p struct {
			IsBackgrounded *bool  `json:"is_backgrounded"`
			Status         string `json:"status"`
		}
		_ = json.Unmarshal(m.Patch, &p)
		switch {
		case p.Status != "" && p.Status != "running" && p.Status != "pending":
			return s.rosterDrop(m.TaskID)
		case p.IsBackgrounded != nil && *p.IsBackgrounded:
			if _, ok := s.roster[m.TaskID]; !ok {
				return s.rosterAdd(line, m.TaskID, "local_bash", "", "", 0)
			}
		}
	case "background_tasks_changed":
		// The whole list of background shells now (subagents are kept from
		// their own lifecycle).
		next := map[string]agent.BackgroundTask{}
		for id, t := range s.roster {
			if t.Kind == agent.BgSubagent {
				next[id] = t
			}
		}
		for _, w := range m.Tasks {
			if w.TaskType != "local_bash" && w.TaskType != taskWorkflow {
				continue
			}
			t := s.roster[w.TaskID]
			if t.ID == "" {
				t = s.bgTask(line, w.TaskID, w.TaskType, "", w.Description, w.StartTime)
			}
			if w.Description != "" && t.Kind != agent.BgWorkflow {
				t.Description = w.Description
			}
			if w.StartTime != 0 {
				t.StartedAt = w.StartTime
			}
			next[w.TaskID] = t
		}
		return s.rosterSet(next)
	case "task_progress":
		t, ok := s.roster[m.TaskID]
		if !ok {
			return nil
		}
		var u struct {
			ToolUses int `json:"tool_uses"`
		}
		_ = json.Unmarshal(m.Usage, &u)
		if m.Description != "" {
			t.Progress = m.Description
		}
		if u.ToolUses > 0 {
			t.ToolUses = u.ToolUses
		}
		t.LastAt = line.Time
		if t.Kind == agent.BgWorkflow && len(m.WorkflowProgress) > 0 {
			if s.wfAgents == nil {
				s.wfAgents = map[string]map[int]string{}
			}
			states := s.wfAgents[m.TaskID]
			if states == nil {
				states = map[int]string{}
				s.wfAgents[m.TaskID] = states
			}
			for _, p := range m.WorkflowProgress {
				if p.Type == "workflow_agent" && p.State != "" {
					states[p.Index] = p.State
				}
			}
			t.Agents, t.AgentsDone, t.AgentsFailed = 0, 0, 0
			for _, st := range states {
				switch {
				case st == "done":
					t.AgentsDone++
				case wfAgentEnded(st):
					t.AgentsFailed++ // failed, cancelled, skipped: ended, not done (Sol)
				default:
					t.Agents++
				}
			}
		}
		s.roster[m.TaskID] = t
		return s.rosterUpdate()
	case "task_notification":
		if !s.turnOpen {
			s.notified = true
		}
		return s.rosterDrop(m.TaskID)
	}
	return nil
}

// bgTask builds a background task from what the agent said of it, with the
// command and kind of the tool call that launched it when known.
func (s *session) bgTask(line runner.Line, id, taskType, toolUseID, desc string, startedAt int64) agent.BackgroundTask {
	t := agent.BackgroundTask{ID: id, Kind: agent.BgCommand, Description: desc, StartedAt: startedAt, LastAt: line.Time}
	if startedAt == 0 {
		t.StartedAt = line.Time
	}
	switch {
	case taskType == taskWorkflow:
		t.Kind = agent.BgWorkflow
	case taskType != "" && taskType != "local_bash":
		t.Kind = agent.BgSubagent
	}
	if it, ok := s.tools[toolUseID]; ok && it != nil {
		switch it.Type {
		case agent.ItemCommand:
			var c agent.Command
			if json.Unmarshal(it.Payload, &c) == nil {
				t.Command = c.Input
			}
		case agent.ItemTool:
			var tl agent.Tool
			if json.Unmarshal(it.Payload, &tl) == nil && tl.Name == "Monitor" {
				t.Kind = agent.BgMonitor
				var in struct {
					Command string `json:"command"`
				}
				_ = json.Unmarshal(tl.Input, &in)
				t.Command = in.Command
			}
		}
	}
	return t
}

func (s *session) rosterAdd(line runner.Line, id, taskType, toolUseID, desc string, startedAt int64) []agent.Update {
	if id == "" {
		return nil
	}
	s.roster[id] = s.bgTask(line, id, taskType, toolUseID, desc, startedAt)
	return s.rosterUpdate()
}

func (s *session) rosterDrop(id string) []agent.Update {
	delete(s.wfAgents, id)
	if _, ok := s.roster[id]; !ok {
		return nil
	}
	delete(s.roster, id)
	return s.rosterUpdate()
}

func (s *session) rosterSet(next map[string]agent.BackgroundTask) []agent.Update {
	// A task the full list no longer has takes its agents' states with it,
	// so a task id used again starts counting afresh (Sol).
	for id := range s.wfAgents {
		if _, ok := next[id]; !ok {
			delete(s.wfAgents, id)
		}
	}
	s.roster = next
	return s.rosterUpdate()
}

// Background implements agent.BackgroundRoster: the list, oldest first.
func (s *session) Background() []agent.BackgroundTask {
	return *s.rosterUpdate()[0].Thread.Background
}

// rosterUpdate reports the whole list, oldest first.
func (s *session) rosterUpdate() []agent.Update {
	list := make([]agent.BackgroundTask, 0, len(s.roster))
	for _, t := range s.roster {
		list = append(list, t)
	}
	slices.SortFunc(list, func(a, b agent.BackgroundTask) int {
		if a.StartedAt != b.StartedAt {
			return cmp.Compare(a.StartedAt, b.StartedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return []agent.Update{{Thread: &agent.ThreadDelta{Background: &list}}}
}

// applyLifecycle reads the agent's delivery receipts. A steer is delivered when
// its uuid is "started".
func (s *session) applyLifecycle(m wireLine) []agent.Update {
	if m.State == "started" && s.steers[m.CommandUUID] {
		delete(s.steers, m.CommandUUID)
		return []agent.Update{{Steer: &agent.SteerUpdate{MessageID: m.CommandUUID, State: agent.SteerDelivered}}}
	}
	if m.State == "started" && m.CommandUUID == s.turnUUID {
		return []agent.Update{{Run: &agent.RunUpdate{Status: agent.RunRunning}}}
	}
	return nil
}

// applyStream accumulates text and thinking as they are produced. Nothing is
// emitted here: Flush hands out the text on the thread manager's timer, and the
// "assistant" line commits the finished block.
func (s *session) applyStream(line runner.Line, m wireLine) []agent.Update {
	var e wireEvent
	if json.Unmarshal(m.Event, &e) != nil {
		return nil
	}
	switch e.Type {
	case "message_start":
		if e.Message != nil {
			s.msgID = e.Message.ID
			s.msgBlock = map[int]*block{}
		}
	case "content_block_start":
		if e.ContentBlock == nil || s.msgID == "" {
			return nil
		}
		typ := ""
		switch e.ContentBlock.Type {
		case "text":
			typ = agent.ItemAssistantMessage
		case "thinking":
			typ = agent.ItemReasoning
		default:
			return nil
		}
		n := s.textN[s.msgID]
		s.textN[s.msgID] = n + 1
		s.msgBlock[e.Index] = &block{itemID: s.blockID(s.msgID, n), typ: typ, pos: pos(line.Seq, 0)}
	case "content_block_delta":
		b := s.msgBlock[e.Index]
		if b == nil || e.Delta == nil {
			return nil
		}
		switch e.Delta.Type {
		case "text_delta":
			b.text.WriteString(e.Delta.Text)
			b.dirty = true
		case "thinking_delta":
			b.text.WriteString(e.Delta.Thinking)
			b.dirty = true
		}
	}
	return nil
}

// id builds an item or request id. Every id carries the thread, because the
// agent's own ids (request ids above all) repeat across threads and across
// processes of one thread, and the store keys items globally.
func (s *session) id(parts ...string) string {
	return s.thread.ID + "/" + strings.Join(parts, ":")
}

func (s *session) blockID(msgID string, n int) string {
	return s.id("msg", msgID, fmt.Sprint(n))
}

// Flush returns the text of blocks that changed since the last call.
func (s *session) Flush(nowMs int64) []agent.Update {
	var out []agent.Update
	idx := make([]int, 0, len(s.msgBlock))
	for i := range s.msgBlock {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		b := s.msgBlock[i]
		if !b.dirty {
			continue
		}
		b.dirty = false
		out = append(out, agent.Update{Stream: &agent.StreamUpdate{ItemID: b.itemID, Type: b.typ, Pos: b.pos, Text: b.text.String()}})
	}
	return out
}

// applyAssistant commits finished blocks. With partial messages on, the agent
// sends one "assistant" line per finished content block.
func (s *session) applyAssistant(line runner.Line, m wireLine) []agent.Update {
	var msg wireMessage
	if json.Unmarshal(m.Message, &msg) != nil {
		return nil
	}
	if msg.Usage != nil && m.ParentToolUseID == "" {
		if n := msg.Usage.context(); n > 0 {
			s.ctxTokens, s.ctxModel = n, msg.Model
		}
	}
	var blocks []wireBlock
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return nil
	}
	var out []agent.Update
	for i, b := range blocks {
		switch b.Type {
		case "text", "thinking":
			n := s.doneN[msg.ID]
			s.doneN[msg.ID] = n + 1
			id := s.blockID(msg.ID, n)
			p := pos(line.Seq, i)
			if sb := s.findBlock(id); sb != nil {
				p = sb.pos // keep the position the stream gave it
				sb.dirty = false
			}
			var it *agent.Item
			if b.Type == "text" {
				it = s.item(id, p, agent.ItemAssistantMessage, agent.ItemCompleted, agent.AssistantMessage{Text: b.Text}, line.Time)
				s.lastText = it
			} else {
				if strings.TrimSpace(b.Thinking) == "" {
					continue // thinking the agent did not disclose: nothing to show
				}
				it = s.item(id, p, agent.ItemReasoning, agent.ItemCompleted, agent.Reasoning{Text: b.Thinking}, line.Time)
			}
			it.CompletedAt = line.Time
			out = append(out, itemUpdate(it))
		case "tool_use":
			if it := s.toolItem(line, i, b); it != nil {
				s.tools[b.ID] = it
				out = append(out, itemUpdate(it))
			}
		}
	}
	return out
}

func (s *session) findBlock(id string) *block {
	for _, b := range s.msgBlock {
		if b.itemID == id {
			return b
		}
	}
	return nil
}

// toolItem builds the timeline item for a tool call. Questions and plans get
// their item from the permission request instead, so they return nil here.
func (s *session) toolItem(line runner.Line, n int, b wireBlock) *agent.Item {
	var in map[string]json.RawMessage
	_ = json.Unmarshal(b.Input, &in)
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(in[k], &v)
		return v
	}
	id, p := s.id("tool", b.ID), pos(line.Seq, n)
	switch b.Name {
	case "AskUserQuestion", "ExitPlanMode":
		return nil
	case "Bash":
		var bg bool
		_ = json.Unmarshal(in["run_in_background"], &bg)
		return s.item(id, p, agent.ItemCommand, agent.ItemRunning, agent.Command{Input: str("command"), Description: str("description"), Background: bg}, line.Time)
	case "Edit", "MultiEdit":
		return s.item(id, p, agent.ItemFileChange, agent.ItemRunning, agent.FileChange{Path: str("file_path"), Kind: "edit"}, line.Time)
	case "Write":
		return s.item(id, p, agent.ItemFileChange, agent.ItemRunning, agent.FileChange{Path: str("file_path"), Kind: "create"}, line.Time)
	case "NotebookEdit":
		return s.item(id, p, agent.ItemFileChange, agent.ItemRunning, agent.FileChange{Path: str("notebook_path"), Kind: "notebook"}, line.Time)
	case "Read":
		return s.item(id, p, agent.ItemFileRead, agent.ItemRunning, agent.FileRead{Path: str("file_path")}, line.Time)
	case "Grep", "Glob":
		return s.item(id, p, agent.ItemSearch, agent.ItemRunning, agent.Search{Tool: b.Name, Pattern: str("pattern"), Path: str("path")}, line.Time)
	case "WebSearch":
		return s.item(id, p, agent.ItemWeb, agent.ItemRunning, agent.Web{Query: str("query")}, line.Time)
	case "WebFetch":
		return s.item(id, p, agent.ItemWeb, agent.ItemRunning, agent.Web{URL: str("url")}, line.Time)
	case "TodoWrite":
		var todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		}
		_ = json.Unmarshal(in["todos"], &todos)
		tl := agent.TodoList{}
		for _, t := range todos {
			tl.Steps = append(tl.Steps, agent.TodoStep{Text: t.Content, Status: t.Status})
		}
		// one list per turn: later TodoWrite calls update the same item
		return s.item(s.id("todo", s.turnUUID), p, agent.ItemTodoList, agent.ItemRunning, tl, line.Time)
	case "Agent", "Task":
		return s.item(id, p, agent.ItemSubagent, agent.ItemRunning, agent.Subagent{Name: str("subagent_type"), Prompt: str("prompt")}, line.Time)
	}
	t := agent.Tool{Name: b.Name, Input: b.Input}
	if strings.HasPrefix(b.Name, "mcp__") {
		if parts := strings.SplitN(b.Name, "__", 3); len(parts) == 3 {
			t.Server, t.Name = parts[1], parts[2]
		}
	}
	return s.item(id, p, agent.ItemTool, agent.ItemRunning, t, line.Time)
}

// maxStoredOutput caps what an item keeps of a tool's output. The full text
// stays in the runner log.
const maxStoredOutput = 256 << 10

func tail(sv string, max int) (string, bool) {
	if len(sv) <= max {
		return sv, false
	}
	return sv[len(sv)-max:], true
}

// applyToolResults completes tool items from a "user" line carrying
// tool_result blocks.
func (s *session) applyToolResults(line runner.Line, m wireLine) []agent.Update {
	var msg wireMessage
	if json.Unmarshal(m.Message, &msg) != nil {
		return nil
	}
	var blocks []wireBlock
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return nil // a plain-text user echo
	}
	var res struct {
		Stdout      string `json:"stdout"`
		Stderr      string `json:"stderr"`
		Interrupted bool   `json:"interrupted"`
		IsImage     bool   `json:"isImage"`
	}
	_ = json.Unmarshal(m.ToolUseResult, &res)
	var out []agent.Update
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		it, ok := s.tools[b.ToolUseID]
		if !ok {
			continue
		}
		delete(s.tools, b.ToolUseID)
		text := resultText(b.Content)
		it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCompleted, line.Time, line.Time
		if b.IsError {
			it.Status = agent.ItemFailed
		}
		switch it.Type {
		case agent.ItemCommand:
			var c agent.Command
			_ = json.Unmarshal(it.Payload, &c)
			full := res.Stdout
			if res.Stderr != "" {
				if full != "" {
					full += "\n"
				}
				full += res.Stderr
			}
			if full == "" {
				full = text
			}
			c.OutputBytes = int64(len(full))
			c.Output, c.Truncated = tail(full, maxStoredOutput)
			if res.Interrupted {
				it.Status = agent.ItemInterrupted
			}
			it.Payload = mustJSON(c)
		case agent.ItemFileRead:
			var r agent.FileRead
			_ = json.Unmarshal(it.Payload, &r)
			r.IsImage = res.IsImage
			it.Payload = mustJSON(r)
		case agent.ItemTool:
			var t agent.Tool
			_ = json.Unmarshal(it.Payload, &t)
			t.Output, _ = tail(text, maxStoredOutput)
			t.Failed = b.IsError
			// Pictures in the result (a screenshot) are cut out: the item
			// names them, the bytes go to the hub's media store.
			var blobs []agent.Blob
			t.Images, blobs, t.ImagesOmitted = agent.ToolImages(s.thread.ID, it.ID, resultImages(b.Content))
			it.Payload = mustJSON(t)
			if len(blobs) > 0 {
				u := itemUpdate(it)
				u.Blobs = blobs
				out = append(out, u)
				continue
			}
		case agent.ItemSubagent:
			var sa agent.Subagent
			_ = json.Unmarshal(it.Payload, &sa)
			sa.Result, _ = tail(text, maxStoredOutput)
			it.Payload = mustJSON(sa)
		case agent.ItemTodoList:
			it.Status = agent.ItemRunning // the list stays live until the turn ends
			it.CompletedAt = 0
			s.tools["todo:"+s.turnUUID] = it
		}
		out = append(out, itemUpdate(it))
	}
	return out
}

// resultImages are the base64 images of a tool_result's content blocks
// ({"type":"image","source":{"type":"base64","media_type":...,"data":...}}).
func resultImages(raw json.RawMessage) []string {
	var blocks []struct {
		Type   string `json:"type"`
		Source struct {
			Type string `json:"type"`
			Data string `json:"data"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		if b.Type == "image" && b.Source.Type == "base64" && b.Source.Data != "" {
			out = append(out, b.Source.Data)
		}
	}
	return out
}

// resultText flattens a tool_result's content, which is a string or a list of
// blocks, to its text.
func resultText(raw json.RawMessage) string {
	var sv string
	if json.Unmarshal(raw, &sv) == nil {
		return sv
	}
	var blocks []wireBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type canUseTool struct {
	Subtype     string            `json:"subtype"`
	ToolName    string            `json:"tool_name"`
	DisplayName string            `json:"display_name"`
	Input       json.RawMessage   `json:"input"`
	ToolUseID   string            `json:"tool_use_id"`
	Description string            `json:"description"`
	Title       string            `json:"title"`
	Reason      string            `json:"decision_reason"`
	BlockedPath string            `json:"blocked_path"`
	Suggestions []json.RawMessage `json:"permission_suggestions"`
}

// applyControlRequest turns a permission request into a request row and the
// card that shows it. Other request kinds are answered by the thread manager
// with a default; they produce nothing here.
func (s *session) applyControlRequest(line runner.Line, m wireLine) []agent.Update {
	var r canUseTool
	if json.Unmarshal(m.Request, &r) != nil || r.Subtype != "can_use_tool" {
		return nil
	}
	if s.retired != "" {
		return nil // approvals are disabled for this process; it is being stopped
	}
	if old, live := s.requests[m.RequestID]; live {
		prev := s.reqInput[old.ID]
		if prev.ToolName == r.ToolName && prev.ToolUseID == r.ToolUseID && string(prev.Input) == string(r.Input) {
			return nil // the same request again: one card, one answer
		}
		// A different request under an id that is still open. The agent
		// matches answers by that id, so from here on an answer meant for one
		// request could be taken for another, and nothing the hub stores can
		// prevent that on the agent's side. Fail closed for the whole process:
		// close every request it has open, accept no new one (not even this),
		// and report the process as one that must be retired.
		natives := make([]string, 0, len(s.requests))
		for native := range s.requests {
			natives = append(natives, native)
		}
		sort.Strings(natives)
		var out []agent.Update
		for _, native := range natives {
			out = append(out, s.withdraw(line, native)...)
		}
		s.retired = "the agent reused a request id that was still open"
		note := s.item(s.id("fatal", fmt.Sprint(line.Seq)), pos(line.Seq, 91), agent.ItemError, agent.ItemFailed,
			agent.ErrorItem{Class: agent.FailUnknown, Message: "The agent broke the approval protocol. Its process is being stopped; send a message to continue in a new one."}, line.Time)
		note.CompletedAt = line.Time
		return append(out, itemUpdate(note), agent.Update{Fatal: &agent.FatalOutcome{Proc: s.proc, Reason: s.retired}})
	}
	var out []agent.Update
	req := &agent.Request{
		// the line's sequence makes the id unique even when a later process of
		// this thread reuses the same native request id
		ID: s.id("req", fmt.Sprint(line.Seq), m.RequestID), ThreadID: s.thread.ID, NativeID: m.RequestID,
		Status: agent.ReqPending, CreatedAt: line.Time, Proc: s.proc,
	}
	var it *agent.Item
	p := pos(line.Seq, 0)
	switch r.ToolName {
	case "AskUserQuestion":
		var in struct {
			Questions []agent.QuestionSpec `json:"questions"`
		}
		_ = json.Unmarshal(r.Input, &in)
		q := agent.Question{RequestID: req.ID, Questions: in.Questions}
		req.Kind, req.Payload = agent.ReqQuestion, mustJSON(q)
		it = s.item(s.id("question", fmt.Sprint(line.Seq), m.RequestID), p, agent.ItemQuestion, agent.ItemWaiting, q, line.Time)
	case "ExitPlanMode":
		var in struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(r.Input, &in)
		pl := agent.Plan{Markdown: in.Plan, RequestID: req.ID}
		req.Kind, req.Payload = agent.ReqPlan, mustJSON(pl)
		it = s.item(s.id("plan", fmt.Sprint(line.Seq), m.RequestID), p, agent.ItemPlan, agent.ItemWaiting, pl, line.Time)
	default:
		a := agent.Approval{
			RequestID: req.ID, Kind: approvalKind(r.ToolName), Title: approvalTitle(r),
			Detail: approvalDetail(r), Reason: r.Reason, ToolName: r.ToolName, Input: r.Input,
			Options: []agent.ApprovalOption{{ID: agent.DecideAllow, Label: "Allow"}},
		}
		if len(sessionSuggestions(r.Suggestions)) > 0 {
			a.Options = append(a.Options, agent.ApprovalOption{ID: agent.DecideAllowSession, Label: "Always allow this session"})
		}
		a.Options = append(a.Options, agent.ApprovalOption{ID: agent.DecideDeny, Label: "Deny"})
		req.Kind, req.Payload = a.Kind, mustJSON(a)
		it = s.item(s.id("approval", fmt.Sprint(line.Seq), m.RequestID), p, agent.ItemApproval, agent.ItemWaiting, a, line.Time)
	}
	req.ItemID = it.ID
	s.requests[m.RequestID], s.reqItem[m.RequestID] = req, it
	s.reqInput[req.ID] = r
	s.byID[req.ID] = req
	rc := *req
	out = append(out, agent.Update{Request: &rc}, itemUpdate(it))
	if tool, ok := s.tools[r.ToolUseID]; ok {
		tool.Status, tool.UpdatedAt = agent.ItemWaiting, line.Time
		out = append(out, itemUpdate(tool))
	}
	return append(out, agent.Update{Run: &agent.RunUpdate{Status: agent.RunWaiting}})
}

// sessionSuggestions keeps the permission suggestions that last for the
// session only. "Always allow this session" is offered, and honoured, only
// when at least one exists.
func sessionSuggestions(all []json.RawMessage) []json.RawMessage {
	var keep []json.RawMessage
	for _, sug := range all {
		var d struct {
			Destination string `json:"destination"`
		}
		if json.Unmarshal(sug, &d) == nil && d.Destination == "session" {
			keep = append(keep, sug)
		}
	}
	return keep
}

func approvalKind(tool string) string {
	switch tool {
	case "Bash":
		return agent.ReqCommand
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return agent.ReqFileChange
	case "Read":
		return agent.ReqFileRead
	}
	return agent.ReqTool
}

func approvalTitle(r canUseTool) string {
	if r.Title != "" {
		return r.Title
	}
	switch approvalKind(r.ToolName) {
	case agent.ReqCommand:
		return "Run a command"
	case agent.ReqFileChange:
		return "Change a file"
	case agent.ReqFileRead:
		return "Read a file"
	}
	name := r.DisplayName
	if name == "" {
		name = r.ToolName
	}
	return "Use " + name
}

func approvalDetail(r canUseTool) string {
	var in map[string]json.RawMessage
	_ = json.Unmarshal(r.Input, &in)
	for _, k := range []string{"command", "file_path", "notebook_path", "url", "query"} {
		var v string
		if json.Unmarshal(in[k], &v) == nil && v != "" {
			return v
		}
	}
	return r.Description
}

// resolve records the answer the hub sent for a request.
func (s *session) resolve(line runner.Line, req *agent.Request, behavior, message string, interrupt, remembered bool, updated json.RawMessage) []agent.Update {
	decision := agent.DecideDeny
	switch {
	case behavior == "allow" && remembered:
		decision = agent.DecideAllowSession
	case behavior == "allow":
		decision = agent.DecideAllow
	case interrupt:
		decision = agent.DecideCancel
	}
	req.Status, req.ResolvedAt = agent.ReqResolved, line.Time
	answer := agent.Response{Decision: decision, Feedback: message}
	if req.Kind == agent.ReqQuestion && behavior == "allow" {
		var in struct {
			Answers map[string]string `json:"answers"`
		}
		_ = json.Unmarshal(updated, &in)
		answer = agent.Response{Answers: in.Answers}
	}
	req.Answer = mustJSON(answer)
	rc := *req
	out := []agent.Update{{Request: &rc}}
	if it := s.reqItem[req.NativeID]; it != nil {
		it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCompleted, line.Time, line.Time
		switch it.Type {
		case agent.ItemApproval:
			var a agent.Approval
			_ = json.Unmarshal(it.Payload, &a)
			a.Decision, a.Feedback = decision, message
			it.Payload = mustJSON(a)
		case agent.ItemPlan:
			var p agent.Plan
			_ = json.Unmarshal(it.Payload, &p)
			p.Decision = decision
			it.Payload = mustJSON(p)
		case agent.ItemQuestion:
			var q agent.Question
			_ = json.Unmarshal(it.Payload, &q)
			var in struct {
				Answers map[string]string `json:"answers"`
			}
			_ = json.Unmarshal(updated, &in)
			q.Answers = in.Answers
			it.Payload = mustJSON(q)
		}
		out = append(out, itemUpdate(it))
	}
	delete(s.requests, req.NativeID)
	delete(s.reqItem, req.NativeID)
	delete(s.reqInput, req.ID)
	delete(s.byID, req.ID)
	return append(out, agent.Update{Run: &agent.RunUpdate{Status: agent.RunRunning}})
}

// applyCancel closes a request the agent withdrew.
func (s *session) applyCancel(line runner.Line, m wireLine) []agent.Update {
	return s.withdraw(line, m.RequestID)
}

// withdraw closes the pending request with this native id, if there is one.
func (s *session) withdraw(line runner.Line, native string) []agent.Update {
	req, ok := s.requests[native]
	if !ok {
		return nil
	}
	req.Status = agent.ReqCancelled
	out := []agent.Update{{RequestCancelled: req.ID}}
	if it := s.reqItem[native]; it != nil {
		it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCancelled, line.Time, line.Time
		out = append(out, itemUpdate(it))
	}
	delete(s.requests, native)
	delete(s.reqItem, native)
	delete(s.reqInput, req.ID)
	delete(s.byID, req.ID)
	return out
}

// applyControlResponse reads the agent's answers to our own requests. Every
// answer is reported as a ControlOutcome, success or not: a refused change of
// model or permission mode must be visible to the thread manager, which must
// not dispatch work as if it had happened.
func (s *session) applyControlResponse(m wireLine) []agent.Update {
	var env struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
		Response  struct {
			Model string `json:"model"`
			Mode  string `json:"mode"`
		} `json:"response"`
	}
	if json.Unmarshal(m.Response, &env) != nil {
		return nil
	}
	sub, ok := s.pending[env.RequestID]
	if !ok {
		return nil // not ours, or already answered: a late or foreign response changes nothing
	}
	delete(s.pending, env.RequestID)
	oc := &agent.ControlOutcome{ID: env.RequestID, Subtype: sub, OK: env.Subtype == "success", Error: env.Error, Verified: env.Subtype == "success"}
	out := []agent.Update{{Control: oc}}
	issuedIn, wasInterrupt := s.interruptFor[env.RequestID]
	delete(s.interruptFor, env.RequestID)
	// An answer proves the line arrived, whatever the runner has logged so far.
	delete(s.intents, env.RequestID)
	if !oc.OK {
		if oc.Error == "" {
			oc.Error = "the agent refused the request"
		}
		return out
	}
	switch sub {
	case "interrupt":
		// The turn ends as interrupted only if the agent confirmed an
		// interrupt issued during this same turn, while it is still open. A
		// result that arrives first, or a refusal, leaves the turn to end by
		// its own result.
		if wasInterrupt && s.turnOpen && issuedIn == s.turnUUID {
			s.interrupting = true
		}
	case "initialize":
		ph := agent.PhaseTools
		out = append(out, agent.Update{Thread: &agent.ThreadDelta{Phase: &ph}})
	case "set_permission_mode":
		if pm := papayaMode(env.Response.Mode); pm != "" {
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{PermMode: &pm}})
		} else {
			oc.Verified = false // said yes, but did not say which mode is now in force
		}
	case "set_model":
		if env.Response.Model != "" {
			out = append(out, agent.Update{Thread: &agent.ThreadDelta{Model: &env.Response.Model}})
		} else {
			oc.Verified = false
		}
		return out
	}
	return out
}

// settleOpen closes everything a turn left open, so no row spins forever.
func (s *session) settleOpen(line runner.Line, status agent.ItemStatus) []agent.Update {
	var out []agent.Update
	for id, it := range s.tools {
		it.Status, it.CompletedAt, it.UpdatedAt = status, line.Time, line.Time
		if it.Type == agent.ItemTodoList {
			it.Status = agent.ItemCompleted
		}
		out = append(out, itemUpdate(it))
		delete(s.tools, id)
	}
	for id, req := range s.requests {
		req.Status = agent.ReqCancelled
		out = append(out, agent.Update{RequestCancelled: req.ID})
		delete(s.byID, req.ID)
		if it := s.reqItem[id]; it != nil {
			it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCancelled, line.Time, line.Time
			out = append(out, itemUpdate(it))
		}
		delete(s.requests, id)
		delete(s.reqItem, id)
		delete(s.reqInput, req.ID)
	}
	sortUpdates(out)
	return out
}

// applyResult ends the turn.
func (s *session) applyResult(line runner.Line, m wireLine) []agent.Update {
	end := &agent.TurnEnd{Status: agent.RunCompleted, Result: m.Result, Usage: m.Usage}
	settle := agent.ItemCompleted
	switch {
	case s.interrupting:
		end.Status, settle = agent.RunInterrupted, agent.ItemInterrupted
	case m.IsError:
		end.Status, settle = agent.RunFailed, agent.ItemFailed
		msg := strings.Join(m.Errors, "; ")
		if msg == "" {
			msg = m.Subtype
		}
		end.Failure = &agent.Failure{Class: agent.FailUnknown, Message: msg}
	}
	out := s.settleOpen(line, settle)
	if end.Status == agent.RunCompleted && s.lastText != nil {
		var a agent.AssistantMessage
		_ = json.Unmarshal(s.lastText.Payload, &a)
		a.Final = true
		s.lastText.Payload, s.lastText.UpdatedAt = mustJSON(a), line.Time
		out = append(out, itemUpdate(s.lastText))
	}
	end.Self = s.turnSelf
	if d := s.contextDelta(m); d != nil {
		out = append(out, agent.Update{Thread: d})
	}
	out = append(out, agent.Update{TurnEnd: end})
	queued := s.queued
	s.endTurn()
	if queued != "" {
		// the message of ours the agent held while its own turn ran
		s.turnUUID, s.turnOpen = queued, true
	}
	return out
}

// contextDelta is the context the turn left, and the window of the model
// that carried it (from the result's modelUsage), or nil if unknown.
func (s *session) contextDelta(m wireLine) *agent.ThreadDelta {
	if s.ctxTokens <= 0 {
		return nil
	}
	tokens := s.ctxTokens
	d := &agent.ThreadDelta{ContextTokens: &tokens}
	window := m.ModelUsage[s.ctxModel].ContextWindow
	if window <= 0 && len(m.ModelUsage) == 1 {
		for _, u := range m.ModelUsage {
			window = u.ContextWindow
		}
	}
	if window > 0 {
		d.ContextWindow = &window
	}
	return d
}

func (s *session) endTurn() {
	s.turnOpen, s.interrupting, s.phaseSent, s.lastText, s.turnUUID = false, false, false, nil, ""
	s.turnSelf, s.selfInit, s.notified, s.queued = false, false, false, ""
	s.msgBlock = map[int]*block{}
	s.msgID = ""
	// steers the turn never took become the next runs: the thread manager
	// sees no "delivered" for them and requeues.
	for id := range s.steers {
		delete(s.steers, id)
	}
}

// IdleOK reports whether closing the agent now would lose nothing.
func (s *session) IdleOK() bool {
	return !s.turnOpen && len(s.requests) == 0 && len(s.roster) == 0
}

// BackgroundTasks is how many background tasks of the live process are still
// running (agent.BackgroundReporter).
func (s *session) BackgroundTasks() int { return len(s.roster) }

// sortUpdates orders item updates by position so output never depends on map
// iteration order.
func sortUpdates(u []agent.Update) {
	key := func(x agent.Update) (int64, string) {
		if x.Item != nil {
			return x.Item.Pos, x.Item.ID
		}
		return 1<<62 - 1, x.RequestCancelled
	}
	for i := 1; i < len(u); i++ {
		for j := i; j > 0; j-- {
			ap, ai := key(u[j-1])
			bp, bi := key(u[j])
			if ap < bp || (ap == bp && ai <= bi) {
				break
			}
			u[j-1], u[j] = u[j], u[j-1]
		}
	}
}

// wfAgentEnded reports whether a workflow agent's state is an ending one.
func wfAgentEnded(state string) bool {
	switch state {
	case "done", "failed", "error", "cancelled", "canceled", "skipped", "killed":
		return true
	}
	return false
}
