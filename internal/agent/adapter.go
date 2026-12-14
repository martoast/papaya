package agent

import (
	"encoding/json"
	"errors"
	"github.com/martoast/papaya/internal/usage"
	"strings"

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
	// PapayaTools offers the agent Papaya's own MCP server ("papaya": its
	// tools reach other agents, docs agent-messaging): a stdio server,
	// `papaya-runner mcp`, that the runner bridges to the hub. Set only when
	// the hub serves the tools and the runner has runner.CapMCP.
	PapayaTools bool
	// Gateway is the base URL of the Anthropic-compatible service a hub
	// account's key is for (OpenRouter: https://openrouter.ai/api); "" for
	// Anthropic itself. The key is then handed over as an API key.
	Gateway string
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
	// Model and Effort are the thread's at the moment the run started: the
	// run is pinned to them. An agent kind that names the model with every
	// turn (Codex) sends them; one that holds the model in its process
	// (Claude Code) ignores them. "" or "default" means the agent's own.
	Model  string
	Effort string
}

// SentAttachment is an attachment of a message for the agent.
//
// A file has RemotePath: where it is placed on the thread's machine before
// the message is written. An inline image has either Data (its bytes) or
// Placeholder: then the line carries the placeholder where the base64 goes,
// names that spot with a redact pointer, and the hub's sender puts the bytes
// in at the moment of the write (InlinePlaceholder). The hub uses
// Placeholder, so neither its stored outbox row nor the runner's log ever
// holds the image bytes; AttachmentRef.Size must then be the exact byte
// count, which the adapter's size budget counts.
type SentAttachment struct {
	AttachmentRef
	RemotePath  string
	Data        []byte
	Placeholder string
}

// InlinePlaceholder is the string that stands for the base64 bytes of
// attachment attID in the stored line of message messageID. The message id
// is minted by the hub after the person's text was fixed, so the text cannot
// contain it; the sender replaces exactly one quoted occurrence.
func InlinePlaceholder(messageID, attID string) string {
	return "papaya-inline:" + messageID + ":" + attID
}

// SessionPlaceholder is the string that stands for a thread's native session
// id in a stored line, for an agent kind that mints the id itself (Codex:
// the answer to thread/start). A turn's line is built when its run starts,
// which can be before any agent process exists, so the adapter writes this in
// the id's place. The hub's sender holds such a row until the running
// process has opened its session (SessionOpener) and replaces exactly one
// quoted occurrence with the id at the moment of the write, so the line the
// runner logs, and Apply reads back, carries the real id.
func SessionPlaceholder(threadID string) string {
	return "papaya-native-session:" + threadID
}

// SessionOpener is implemented by the Session of an agent kind whose lines
// use SessionPlaceholder.
type SessionOpener interface {
	// NativeSession returns the native session id the running agent process
	// has confirmed open (it answered the request that started or resumed
	// it), or "" while it has not. It is state read from the log, like all
	// of a session's state, so a replay gives the same answer.
	NativeSession() string
}

// SessionStager is implemented by the Session of an agent kind whose start-up
// has two stages (Codex): Initialize writes the handshake alone, and only
// when the process has answered it successfully (the "initialize" control
// outcome) does the thread manager call OpenSession, which writes what opens
// the native session. Nothing that depends on the first answer is written
// before it (reviews/providers-design-c8c406f.md, ruling 2).
type SessionStager interface {
	// OpenSession writes the lines that start or resume the native session.
	// id is the id of its outbox row. It refuses, without writing, while the
	// running process has not answered the handshake. Its control outcome has
	// the subtype "open_session".
	OpenSession(id string, opt LaunchOptions) error
}

// ValidNativeSession reports whether id is safe to put into a line as a JSON
// string and plausible as a session id: 1 to 128 letters, digits, '-' and
// '_'. The id comes from the agent process on the machine, so it is checked
// before it is written back to it.
func ValidNativeSession(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range []byte(id) {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// Adapter knows one agent kind.
type Adapter interface {
	Kind() string
	Capabilities() Caps
	// NewSessionID mints the id of a new native session in the form this
	// agent kind requires (Claude Code: a UUID).
	NewSessionID() string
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

	// Every command takes the id of its outbox row. That id is the runner
	// write id and the correlation id the agent answers with, so identity is
	// owned by the durable outbox, never by a counter in memory
	// (docs/chat/12-review-resolutions.md R1). A command writes one line and
	// changes no state: state changes when the line comes back through Apply,
	// and its effect only when the runner reports it written.
	Initialize(id string, opt LaunchOptions) error
	StartTurn(in TurnInput) error // the write id is in.MessageID
	Steer(in TurnInput) error
	Interrupt(id string) error
	SetModel(id, model string) error
	SetPermissionMode(id, mode string) error
	SetMCPServers(id string, servers map[string]MCPServer) error
	// Respond answers the request with this stored id, asked by this agent
	// process. A request that is not pending, or that belongs to another
	// process, is refused without a write: the agent's own request ids repeat,
	// so they are never accepted as identity here.
	Respond(requestID, proc string, r Response) error

	// IdleOK reports whether closing the agent now would lose nothing: no
	// open turn, request, background task or wakeup.
	IdleOK() bool
}

// SteerReady is a Session that can say whether a steer can be taken now
// (Codex needs its turn announced, with its id): when it cannot, a message
// that would steer is queued instead.
type SteerReady interface {
	SteerReady() bool
}

// TaskStopper is a Session that can stop one of its background tasks (Claude's
// stop_task control request), answered as a ControlOutcome with Subtype
// "stop_task".
type TaskStopper interface {
	StopTask(id, taskID string) error
}

// BackgroundRoster is a Session that lists the background work of its live
// process (agent.BackgroundTask), as it reports it in ThreadDelta.Background.
type BackgroundRoster interface {
	Background() []BackgroundTask
}

// BackgroundReporter is a Session that knows how many background tasks its
// agent process still runs (tasks the agent started and left running when
// its turn ended). Called only from the goroutine that applies the lines.
type BackgroundReporter interface {
	BackgroundTasks() int
}

// Update is one change produced by Session.Apply. Exactly one field is set.
type Update struct {
	Item             *Item        // upsert by ID; whole item
	Blobs            []Blob       // with Item: the bytes of the media it names (agent.Media), stored first
	Request          *Request     // upsert by ID
	RequestCancelled string       // stored id of a request withdrawn by the agent or closed with its process
	Run              *RunUpdate   // the active run changed
	Thread           *ThreadDelta // session id, model, context, limits, phase
	Steer            *SteerUpdate
	Output           *OutputDelta    // live command output; never stored
	Stream           *StreamUpdate   // text still streaming; never stored (12 R2)
	Control          *ControlOutcome // the agent answered one of our control requests
	Fatal            *FatalOutcome   // the agent process can no longer be trusted and must be retired
	AgentTurn        *AgentTurn      // the agent began a turn of its own; the turn's TurnEnd has Self set
	TurnEnd          *TurnEnd
}

// AgentTurn reports a turn the agent began by itself, which no message of
// the hub started: it carried on after one of its background tasks finished,
// or after it was started. It carries no authority: its requests are answered
// by people through Session.Respond like any other.
type AgentTurn struct {
	Cause  string // AgentTurnTask | AgentTurnResume | AgentTurnSelf
	ItemID string // the notice that marks where it began, in the same updates
}

// Causes of an AgentTurn, also the Cause of the notice that marks it.
const (
	AgentTurnTask   = "task_finished" // a background task of the agent's finished
	AgentTurnResume = "resumed"       // the first turn of a process, with no message of ours
	AgentTurnSelf   = "self"          // anything else the agent began by itself
)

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
	// Usage are the account's usage windows the agent reported (sparse,
	// merged by window id; internal/usage).
	Usage        []usage.Window
	Limits       json.RawMessage // rate limit info for the header, as received
	AgentVersion *string
	Commands     []string      // slash commands and skills, from init
	Models       []ModelOption // models the running agent reports available
	// Background replaces the list of background work (empty: none left).
	Background *[]BackgroundTask
}

type SteerUpdate struct {
	MessageID string
	State     string // SteerDelivered | SteerRequeued
}

// FatalOutcome reports a protocol violation after which answers can no longer
// be matched to requests for this agent process. The adapter has already
// closed every request the process had open and will accept no approval for it
// again. The thread manager must cancel every answer not yet delivered to that
// process and stop it; an answer that had already been handed to the runner
// has an unknown outcome. Work continues only in a new process.
type FatalOutcome struct {
	Proc   string
	Reason string
}

// Errors a Session returns from Respond that a caller must tell apart from a
// malformed decision.
var (
	// ErrRequestClosed: the request is not pending any more (answered,
	// withdrawn, closed with its turn or process) or belongs to another agent
	// process than the one named.
	ErrRequestClosed = errors.New("agent: the request is no longer open")
	// ErrProcessRetired: the agent process broke the approval protocol and
	// accepts no answers; work continues only in a new process.
	ErrProcessRetired = errors.New("agent: the agent process is retired")
)

// ControlOutcome is the agent's answer to a control request the hub sent
// (initialize, interrupt, set_model, set_permission_mode, mcp_set_servers).
// The thread manager must treat a failed one as not having happened: a
// refused permission downgrade, for example, must stop the run that needed it.
type ControlOutcome struct {
	ID      string
	Subtype string
	OK      bool
	Error   string
	// Verified is false when the agent said yes without confirming the value
	// it now uses (a mode change answered without a recognised mode). The
	// thread manager must not rely on an unverified change.
	Verified bool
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
	// Self: the turn ended is one the agent began by itself (AgentTurn). It
	// ends the active run only when that run is the agent's own.
	Self bool
}

// HubAccountPrefix marks a thread's Account that names a sign-in the hub
// holds (internal/vault) rather than a folder of the machine's: "hub:" and
// the vault's account id (docs/chat/19-providers.md, 19.13).
const HubAccountPrefix = "hub:"

// AccountMachine marks an imported thread that explicitly keeps the machine's
// own CLI sign-in rather than falling back to a default hub account.
const AccountMachine = "machine"

// HubAccountID returns the vault account id a thread's Account names, and
// whether it names one.
func HubAccountID(account string) (string, bool) {
	id, ok := strings.CutPrefix(account, HubAccountPrefix)
	return id, ok && id != ""
}
