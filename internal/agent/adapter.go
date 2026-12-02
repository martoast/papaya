package agent

import (
	"encoding/json"

	"github.com/martoast/papaya/internal/runner"
)

// Caps says what an agent kind can do. The thread manager and the UI read
// these, never the kind's name.
type Caps struct {
	Steer           bool `json:"steer"`
	Interrupt       bool `json:"interrupt"`
	Resume          bool `json:"resume"`
	Images          bool `json:"images"`
	Documents       bool `json:"documents"`
	Subagents       bool `json:"subagents"`
	Plans           bool `json:"plans"`
	Questions       bool `json:"questions"`
	LiveModelSwitch bool `json:"liveModelSwitch"`
	LiveModeSwitch  bool `json:"liveModeSwitch"`
	MCP             bool `json:"mcp"`
}

// LaunchOptions are the per-launch choices the thread record does not hold.
type LaunchOptions struct {
	AppendSystemPrompt string
	AddDirs            []string
	AllowFullAccess    bool // launch so the thread may later be switched to full access
}

// MCPServer is one server registered with the agent after boot.
type MCPServer struct {
	Type    string            `json:"type"` // "http"
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// TurnInput starts a run.
type TurnInput struct {
	RunID       string
	MessageID   string // the agent echoes this; also the user item's native id
	Text        string
	Attachments []SentAttachment
}

// SentAttachment is an attachment already copied to the thread's machine.
type SentAttachment struct {
	AttachmentRef
	RemotePath string
	Data       []byte // set for images and small PDFs that are sent inline
}

// Adapter knows one agent kind.
type Adapter interface {
	Kind() string
	Capabilities() Caps
	// LaunchSpec builds what the runner needs to start or resume the agent.
	LaunchSpec(t Thread, opt LaunchOptions) (runner.Spec, error)
	// NewSession wraps one thread's runner connection. It does no I/O itself.
	NewSession(t Thread, w Writer) Session
}

// Writer is the part of a runner connection a session writes to.
type Writer interface {
	// Write sends one JSON line to the agent. redact lists JSON Pointer paths
	// the runner must keep out of its log.
	Write(id string, line json.RawMessage, redact []string) error
}

// Session turns one thread's runner lines into updates, and commands into
// lines for the agent.
type Session interface {
	// Apply feeds one runner log line and returns what changed. It must be
	// deterministic: the same lines in the same order give the same updates,
	// whenever and however often they are applied.
	Apply(line runner.Line) ([]Update, error)

	// Flush returns streaming text held back by coalescing or the paragraph
	// filter that is now due. The thread manager calls it on a timer.
	Flush(nowMs int64) []Update

	Initialize(opt LaunchOptions) error
	StartTurn(in TurnInput) error
	Steer(in TurnInput) error
	Interrupt() error
	Respond(nativeRequestID string, r Response) error
	SetModel(model string) error
	SetPermissionMode(mode string) error
	SetMCPServers(servers map[string]MCPServer) error

	// IdleOK reports whether closing the agent now would lose nothing: no
	// open turn, request, background task or wakeup.
	IdleOK() bool
}

// Update is one change produced by Session.Apply. Exactly one field is set.
type Update struct {
	Item             *Item        // upsert by ID; whole item
	Request          *Request     // upsert by NativeID
	RequestCancelled string       // native request id withdrawn by the agent
	Run              *RunUpdate   // the active run changed
	Thread           *ThreadDelta // session id, model, context, limits, phase
	Steer            *SteerUpdate
	Output           *OutputDelta    // live command output; never stored
	Stream           *StreamUpdate   // text still streaming; never stored (12 R2)
	Control          *ControlOutcome // the agent answered one of our control requests
	TurnEnd          *TurnEnd
}

type RunUpdate struct {
	Status RunStatus
	Usage  json.RawMessage
}

// ThreadDelta carries only the fields that changed (nil = unchanged).
type ThreadDelta struct {
	NativeSessionID *string
	Model           *string
	PermMode        *string
	Phase           *string
	ContextTokens   *int
	ContextWindow   *int
	LimitResetAt    *int64
	Limits          json.RawMessage // rate limit info for the header, as received
	AgentVersion    *string
	Commands        []string // slash commands and skills, from init
}

type SteerUpdate struct {
	MessageID string
	State     string // SteerDelivered | SteerRequeued
}

// ControlOutcome is the agent's answer to a control request the hub sent
// (initialize, interrupt, set_model, set_permission_mode, mcp_set_servers).
// The thread manager must treat a failed one as not having happened: a
// refused permission downgrade, for example, must stop the run that needed it.
type ControlOutcome struct {
	ID      string
	Subtype string
	OK      bool
	Error   string
}

// StreamUpdate is the whole text so far of a block that is still streaming.
// The committed Item with the same ID replaces it when the block ends.
type StreamUpdate struct {
	ItemID string
	Type   string // ItemAssistantMessage | ItemReasoning
	Pos    int64
	Text   string
}

type OutputDelta struct {
	ItemID string `json:"itemId"`
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

type TurnEnd struct {
	Status  RunStatus // RunCompleted | RunInterrupted | RunFailed
	Failure *Failure
	Result  string // the final answer text, for agent-to-agent replies
	Usage   json.RawMessage
}
