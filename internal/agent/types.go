// Package agent holds the shared types of Papaya chat: threads, runs, timeline
// items, requests and the events sent to browsers. It is the frozen contract
// between the adapter, the thread manager, the store and the web client
// (docs/chat/03-data-model.md, docs/chat/08-implementation-plan.md section 8.2).
//
// JSON field names here are the wire format of /ws/chat. Change them only by
// agreement, on the chat branch.
package agent

import (
	"encoding/json"
	"strconv"
)

// Agent kinds.
const (
	KindClaude = "claude"
	KindCodex  = "codex"
	KindGemini = "gemini"
)

// Permission modes, as Papaya names them. The adapter maps them to the
// agent's own (docs/chat/02-protocols.md).
const (
	ModeSupervised  = "supervised"
	ModeAcceptEdits = "accept-edits"
	ModeAuto        = "auto"
	ModeFull        = "full"
	ModePlan        = "plan"
)

// ModeRank orders permission modes for the agent-to-agent ceiling: a run
// started by an agent executes at the lower of sender and receiver.
// Plan is not ranked: it is an interaction mode, not a permission level.
func ModeRank(mode string) int {
	switch mode {
	case ModeSupervised:
		return 1
	case ModeAcceptEdits:
		return 2
	case ModeAuto:
		return 3
	case ModeFull:
		return 4
	}
	return 0
}

// ThreadStatus is what the sidebar shows (03-data-model.md section 3.4).
type ThreadStatus string

const (
	ThreadIdle     ThreadStatus = "idle"
	ThreadStarting ThreadStatus = "starting"
	ThreadRunning  ThreadStatus = "running"
	ThreadWaiting  ThreadStatus = "waiting" // a request is pending
	ThreadStopping ThreadStatus = "stopping"
	ThreadFailed   ThreadStatus = "failed"
	ThreadLimited  ThreadStatus = "limited"
	ThreadStopped  ThreadStatus = "stopped" // runner gone (reboot, idle close with error)
)

// Startup phases, from real signals only.
const (
	PhasePreparing  = "preparing"  // uploading or checking the runner
	PhaseLaunching  = "launching"  // process started
	PhaseTools      = "tools"      // initialize answered, MCP servers registering
	PhaseConnecting = "connecting" // first "requesting" status
)

// BackgroundTask is work the agent left running past its turn's own steps:
// a background shell command, a Monitor watching something, or a subagent
// (Claude's task_started / background_tasks_changed). Being listed means it
// is running.
type BackgroundTask struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // BgCommand | BgMonitor | BgSubagent | BgWorkflow
	Description string `json:"description,omitempty"`
	Command     string `json:"command,omitempty"`   // a shell command's or Monitor's command line
	StartedAt   int64  `json:"startedAt,omitempty"` // unix ms
	Progress    string `json:"progress,omitempty"`  // a subagent's latest step
	ToolUses    int    `json:"toolUses,omitempty"`  // a subagent's tool calls so far
	// A workflow (a swarm of agents): how many of its agents run now, how
	// many finished, and how many ended otherwise (failed, cancelled,
	// skipped).
	Agents       int `json:"agents,omitempty"`
	AgentsDone   int `json:"agentsDone,omitempty"`
	AgentsFailed int `json:"agentsFailed,omitempty"`
	// LastAt is when the agent last said anything of this task (its start,
	// a progress line): Home names work silent for long (unix ms).
	LastAt int64 `json:"lastAt,omitempty"`
}

// Kinds of background task.
const (
	BgCommand  = "command"
	BgMonitor  = "monitor"
	BgSubagent = "subagent"
	BgWorkflow = "workflow" // a Workflow script running agents (a swarm)
)

// BackgroundList is a JSON-encoded []BackgroundTask kept as a string so
// Thread stays comparable; on the wire it marshals as a JSON array.
type BackgroundList string

// EncodeBackground encodes tasks into a BackgroundList ("" for none).
func EncodeBackground(ts []BackgroundTask) BackgroundList {
	if len(ts) == 0 {
		return ""
	}
	b, err := json.Marshal(ts)
	if err != nil {
		return ""
	}
	return BackgroundList(b)
}

// Tasks is the list decoded (nil when empty or unreadable).
func (l BackgroundList) Tasks() []BackgroundTask {
	if l == "" {
		return nil
	}
	var ts []BackgroundTask
	if json.Unmarshal([]byte(l), &ts) != nil {
		return nil
	}
	return ts
}

// Count is how many tasks the list holds (0 when it cannot be read).
func (l BackgroundList) Count() int {
	if l == "" {
		return 0
	}
	var ts []json.RawMessage
	if json.Unmarshal([]byte(l), &ts) != nil {
		return 0
	}
	return len(ts)
}

// Summary is the list as the sidebar may carry it: each task's kind only,
// no description or command (those go with the chat itself, to those who
// open it).
func (l BackgroundList) Summary() BackgroundList {
	if l == "" {
		return ""
	}
	var ts []BackgroundTask
	if json.Unmarshal([]byte(l), &ts) != nil {
		return ""
	}
	out := make([]BackgroundTask, 0, len(ts))
	for _, t := range ts {
		out = append(out, BackgroundTask{Kind: t.Kind})
	}
	return EncodeBackground(out)
}

func (l BackgroundList) MarshalJSON() ([]byte, error) {
	if l == "" {
		return []byte("null"), nil
	}
	return []byte(l), nil
}

func (l *BackgroundList) UnmarshalJSON(b []byte) error {
	if string(b) == "null" || len(b) == 0 {
		*l = ""
		return nil
	}
	*l = BackgroundList(b)
	return nil
}

// ModelOption is one model an agent reports it can run, carried on Thread.Models.
type ModelOption struct {
	ID       string `json:"id"`
	Label    string `json:"label,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// ModelList is a JSON-encoded []ModelOption kept as a string so Thread stays
// comparable (== / !=). On the wire it marshals as a JSON array.
type ModelList string

// EncodeModels encodes a slice of ModelOption into a canonical ModelList.
func EncodeModels(ms []ModelOption) ModelList {
	if len(ms) == 0 {
		return ""
	}
	b, err := json.Marshal(ms)
	if err != nil {
		return ""
	}
	return ModelList(b)
}

func (m ModelList) MarshalJSON() ([]byte, error) {
	if m == "" {
		return []byte("null"), nil
	}
	return []byte(m), nil
}

func (m *ModelList) UnmarshalJSON(b []byte) error {
	if string(b) == "null" || len(b) == 0 {
		*m = ""
		return nil
	}
	var ms []ModelOption
	if err := json.Unmarshal(b, &ms); err != nil {
		return err
	}
	*m = EncodeModels(ms)
	return nil
}

// Thread is one conversation with one agent on one machine.
type Thread struct {
	ID      string `json:"id"`
	Owner   string `json:"owner"`
	Name    string `json:"name,omitempty"`  // set = a named agent, addressable by others
	Title   string `json:"title,omitempty"` // generated
	Machine string `json:"machine"`
	// MachineName is the machine's display name as configured on the hub,
	// for the sidebar. Machine stays the verified identity key and is what
	// the thread runs on; this is only ever shown. It is resolved when the
	// thread is created and refreshed when the machine is renamed or
	// verified again; a machine no longer configured keeps the last name
	// known. Empty when the hub never knew one.
	MachineName string `json:"machineName,omitempty"`
	SSHUser     string `json:"sshUser"`

	Cwd          string `json:"cwd"`
	WorktreePath string `json:"worktreePath,omitempty"`
	Branch       string `json:"branch,omitempty"`

	Agent   string    `json:"agent"`
	Account string    `json:"account,omitempty"`
	Model   string    `json:"model,omitempty"`
	Models  ModelList `json:"models,omitempty"`
	// Background is the work the agent has running in the background now
	// (BackgroundTask), shown on the chat and in the sidebar.
	Background BackgroundList `json:"background,omitempty"`
	// Goal is what the chat works toward, if anything (Goal).
	Goal     GoalJSON `json:"goal,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	PermMode string   `json:"permMode"`
	Access   string   `json:"access,omitempty"` // agent-to-agent level: read | message | control

	NativeSessionID string `json:"nativeSessionId,omitempty"`
	NativeOpened    bool   `json:"nativeOpened"`

	// Natives are the native sessions of the provider accounts the thread
	// used before (NativeList; docs/chat/19-providers.md 19.8): switching
	// back to one resumes it. The current one is NativeSessionID. Hub only.
	Natives NativeList `json:"-"`
	// Switch* is a change of agent the person chose that takes effect on the
	// next message (handoff.go in internal/threads): the old process ends
	// once idle, the next run starts the new agent with the conversation
	// handed over. All empty when none is pending.
	SwitchAgent   string `json:"switchAgent,omitempty"`
	SwitchAccount string `json:"switchAccount,omitempty"`
	SwitchModel   string `json:"switchModel,omitempty"`
	SwitchEffort  string `json:"switchEffort,omitempty"`
	// SwitchFor is the run a pending switch was made for when one message
	// asked for another driver (UserMessage.Driver): the chat's default
	// (Home*) is kept, and the next run without a driver goes back to it.
	// Empty for a switch the person chose for the chat (thread.set).
	SwitchFor string `json:"switchFor,omitempty"`
	// Home* is the chat's default driver while its loaded engine (Agent,
	// Account, Model, Effort) answers a message that asked for another.
	// Empty when the loaded engine is the default.
	HomeAgent   string `json:"homeAgent,omitempty"`
	HomeAccount string `json:"homeAccount,omitempty"`
	HomeModel   string `json:"homeModel,omitempty"`
	HomeEffort  string `json:"homeEffort,omitempty"`
	// Payer is whose account the loaded engine runs on when it is not the
	// chat owner's (a teammate's own account, on a chat shared with them);
	// "" for the owner. Its process is closed once its run ends.
	Payer string `json:"payer,omitempty"`
	// AwayNote is what people on linked Papayas asked and their own models
	// answered in this chat since the agent's last turn (AwayAnswer), told
	// to the agent at the start of its next turn, then cleared. Hub only.
	AwayNote string `json:"-"`
	// Digest is a rolling text digest of the chat's runs up to DigestTo
	// (P4): what each person asked and each agent finally answered, built by
	// Papaya from the transcript (no model). A full handoff carries it and
	// only the runs after it, so a long chat hands over cheaply. Hub only.
	Digest   string `json:"-"`
	DigestTo int    `json:"-"`
	// Notes are what the chat's agents keep for whichever model answers next
	// (the chat_state tool): decisions, rules, what is open. NotesTo is the
	// last run when they were written. Hub only.
	Notes   string `json:"-"`
	NotesTo int    `json:"-"`
	// Conductor marks the person's Conductor (internal/conductor): the one
	// chat per person that runs the others. Set when it is created, never
	// changed.
	Conductor bool `json:"conductor,omitempty"`
	// ConfigDir is an optional non-default CLI config dir (e.g. a Claude
	// profile dir like /home/hp/.claude-profiles/account2) preserved on
	// imported sessions so --resume finds the transcript even with a hub account.
	ConfigDir string `json:"configDir,omitempty"`

	Status           ThreadStatus `json:"status"`
	Phase            string       `json:"phase,omitempty"`
	ActiveRunID      string       `json:"activeRunId,omitempty"`
	PendingRequestID string       `json:"pendingRequestId,omitempty"`
	PendingKind      string       `json:"pendingKind,omitempty"` // approval | question
	LastError        string       `json:"lastError,omitempty"`
	LastErrorClass   string       `json:"lastErrorClass,omitempty"`
	LimitResetAt     int64        `json:"limitResetAt,omitempty"`
	Offline          bool         `json:"offline,omitempty"` // machine unreachable; Status keeps its last value

	// ActiveRunStartedAt is when the active run began running (its
	// Run.StartedAt: the agent took it up, not when it was queued), so the
	// sidebar can count "Working 2m 14s" itself. 0 while no run is active
	// or the active one has not begun running yet.
	ActiveRunStartedAt int64 `json:"activeRunStartedAt,omitempty"`
	// LastRunStatus and LastRunEndedAt describe the most recently finished
	// run (completed, interrupted, failed or cancelled; Run.CompletedAt),
	// so the sidebar can show "Done" only for a run that completed, and
	// "Failed". Empty and 0 until a run has finished.
	LastRunStatus  RunStatus `json:"lastRunStatus,omitempty"`
	LastRunEndedAt int64     `json:"lastRunEndedAt,omitempty"`
	// Attention is a condition the person must see on the thread's row that
	// is not a run status; the zero value (left out of the JSON) when there
	// is none. The hub sets and clears it (Attention*).
	Attention Attention `json:"attention,omitzero"`

	LastSeq   int64 `json:"lastSeq"`
	RunnerSeq int64 `json:"-"`
	// AttachGen is the last writer generation given to the runner. Stored, so
	// it keeps rising across hub restarts.
	AttachGen int64 `json:"-"`
	// RunnerLogID is the identity of the runner log RunnerSeq refers to. A
	// runner that answers with another log id has lost or replaced the log,
	// and its sequence numbers mean nothing against the stored ones.
	RunnerLogID string `json:"-"`
	// RunnerProc is the agent process the applied runner log last showed
	// running ("" when none). Stored, never announced: after a hub restart
	// it tells which idle threads may still hold an agent process, so they
	// are reattached and idle-closed (threads/idle.go).
	RunnerProc string `json:"-"`
	// DeletingAt is when the thread's deletion began (unix ms; 0: not being
	// deleted). Stored, never announced: from then on the thread takes no
	// command or subscription, and a hub that stops before the deletion
	// ends completes it at its next start (threads/delete.go).
	DeletingAt int64 `json:"-"`

	ContextTokens int `json:"contextTokens,omitempty"`
	ContextWindow int `json:"contextWindow,omitempty"`

	ParentThreadID string `json:"parentThreadId,omitempty"`
	LastLine       string `json:"lastLine,omitempty"` // newest visible text, for the sidebar
	// QueuedCount is how many runs wait behind the active one.
	QueuedCount int `json:"queuedCount,omitempty"`

	PinnedAt int64 `json:"pinnedAt,omitempty"`
	// ProjectID is the project the chat is in ("" for none; Project).
	ProjectID string `json:"projectId,omitempty"`
	// ProjectSeen is the project and brief revision the agent was last told
	// of ("<id>#<rev>"), so a turn tells it again only after a change. Hub only.
	ProjectSeen string `json:"-"`
	// ProjectLead marks the project's lead chat: the session the person
	// made the project with, which sets its brief and runs its other chats
	// (a Conductor for one project). At most one live lead per project.
	ProjectLead bool  `json:"projectLead,omitempty"`
	SettledAt   int64 `json:"settledAt,omitempty"`
	ArchivedAt  int64 `json:"archivedAt,omitempty"`
	CreatedAt   int64 `json:"createdAt"`
	UpdatedAt   int64 `json:"updatedAt"`
}

// Attention is something about a thread the person must act on.
type Attention struct {
	Kind string `json:"kind"` // one of the Attention* kinds
	Text string `json:"text"` // one short sentence a person can act on
}

// Attention kinds: a closed set. One shows at a time; quarantined goes over
// the others.
const (
	// AttentionQuarantined: the thread's machine is quarantined (its
	// identity could not be confirmed, or changed). Cleared when the
	// machine is verified again.
	AttentionQuarantined = "quarantined"
	// AttentionNotReady: the agent could not be started on the machine
	// (its launch was refused, or starting failed too often in a row; the
	// text says what to fix). Cleared when an agent process starts.
	AttentionNotReady = "not_ready"
	// AttentionNotSent: a message or an approval answer of this thread was
	// withdrawn before it was sent. Cleared by the next message sent in the
	// thread that is accepted.
	AttentionNotSent = "not_sent"
	// AttentionDeleting: the thread is being deleted. It takes no command
	// and no subscription any more, and stays listed until its deletion
	// completes; the text says what the deletion waits for ("Deleting:
	// waiting for <machine>"). Never cleared: the thread leaves the
	// sidebar (shell.removed) when it is gone.
	AttentionDeleting = "deleting"
)

// RunStatus is the life of one user message.
type RunStatus string

const (
	RunQueued      RunStatus = "queued"
	RunStarting    RunStatus = "starting"
	RunRunning     RunStatus = "running"
	RunWaiting     RunStatus = "waiting"
	RunCompleted   RunStatus = "completed"
	RunInterrupted RunStatus = "interrupted"
	RunFailed      RunStatus = "failed"
	// RunCancelled: a queued run the person removed before it started. It never
	// reached the agent.
	RunCancelled RunStatus = "cancelled"
)

// Active reports whether the run occupies the agent.
func (s RunStatus) Active() bool {
	return s == RunStarting || s == RunRunning || s == RunWaiting
}

// Run origins.
const (
	OriginHuman    = "human"
	OriginAgent    = "agent"    // a message from another agent
	OriginWake     = "wake"     // a reply or needs-human notice coming back
	OriginSchedule = "schedule" // reserved
	// OriginSelf: the agent began the turn by itself (AgentTurn). The run has
	// no message: its UserItemID is the notice that marks where it began. It
	// carries no person's authority (Decider.Authority "none") and runs at the
	// thread's own permission mode.
	OriginSelf = "self"
	// OriginVoice: the person, speaking on a voice call to their Conductor
	// (internal/voice). Their authority, carried by the hub from the approved
	// browser that started the call.
	OriginVoice = "voice"
)

// Failure classes.
const (
	FailUsageLimit = "usage_limit"
	FailAgentExit  = "agent_exit"
	FailStartup    = "startup"
	FailNoSession  = "no_session" // "No conversation found with session ID"
	FailAPI        = "api"
	FailUnknown    = "unknown"
)

// Failure describes why a run did not complete.
type Failure struct {
	Class     string `json:"class"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	ResetAt   int64  `json:"resetAt,omitempty"`
	Stderr    string `json:"stderr,omitempty"` // tail, startup failures only
}

// Run is one turn: a user (or agent) message and everything it caused.
type Run struct {
	ID         string    `json:"id"`
	ThreadID   string    `json:"threadId"`
	Ordinal    int       `json:"ordinal"`
	UserItemID string    `json:"userItemId"`
	Status     RunStatus `json:"status"`
	QueuePos   int       `json:"queuePos,omitempty"` // 1-based while queued

	Origin         string `json:"origin"`
	SenderThreadID string `json:"senderThreadId,omitempty"`
	SenderMode     string `json:"senderMode,omitempty"` // permission ceiling for this run
	Hop            int    `json:"hop"`
	AgentMessageID string `json:"agentMessageId,omitempty"`

	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Output       json.RawMessage `json:"output,omitempty"`

	RequestedAt int64 `json:"requestedAt"`
	StartedAt   int64 `json:"startedAt,omitempty"`
	CompletedAt int64 `json:"completedAt,omitempty"`

	Failure          *Failure        `json:"failure,omitempty"`
	Usage            json.RawMessage `json:"usage,omitempty"`
	CheckpointBefore string          `json:"checkpointBefore,omitempty"`
	CheckpointAfter  string          `json:"checkpointAfter,omitempty"`

	// Agent, Account, Model and Effort are what the run was started with
	// (set when it starts), so each answer knows which agent wrote it.
	Agent   string `json:"agent,omitempty"`
	Account string `json:"account,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	// Payer is whose subscription or key the run used (the chat's owner
	// until people bring their own accounts; Driver.Payer).
	Payer string `json:"payer,omitempty"`
	// HandoffItemID names the handoff item of a run that began with another
	// agent's conversation handed over (ItemHandoff).
	HandoffItemID string `json:"handoffItemId,omitempty"`

	// Decider is the authorisation under which the run was asked for: the
	// caller whose command created it (12 T7). Store only, never on the
	// wire (as Request.Proc): every line written on the run's behalf when
	// it starts later carries it to the hub's dispatch gate. The store
	// writes it with the run and never changes it.
	Decider Decider `json:"-"`
}

// Decider is the authorisation a change was decided under (12 T7), as the
// store keeps it with an outbox row (store.OutboxEntry) and a run.
// Authority is "" when not recorded (unknown), "none" when the change
// carries no person session's authority, "person" when it does (the
// constants are store.Authority*). Policy is the policy version the caller
// was authorised under (0: no caller), Login and Node the caller's,
// NotAfter the end of the deciding person session (unix milliseconds, the
// last allowed moment; 0: none).
type Decider struct {
	Authority string
	Policy    int64
	Login     string
	Node      string
	NotAfter  int64
}

// ItemStatus is shared by every timeline item.
type ItemStatus string

const (
	ItemPending     ItemStatus = "pending"
	ItemRunning     ItemStatus = "running"
	ItemWaiting     ItemStatus = "waiting"
	ItemCompleted   ItemStatus = "completed"
	ItemFailed      ItemStatus = "failed"
	ItemCancelled   ItemStatus = "cancelled"
	ItemInterrupted ItemStatus = "interrupted"
)

// Item types (03-data-model.md section 3.3). The payload type for each is
// named next to it.
const (
	ItemUserMessage      = "user_message"      // UserMessage
	ItemAssistantMessage = "assistant_message" // AssistantMessage
	ItemReasoning        = "reasoning"         // Reasoning
	ItemCommand          = "command"           // Command
	ItemFileChange       = "file_change"       // FileChange
	ItemFileRead         = "file_read"         // FileRead
	ItemSearch           = "search"            // Search
	ItemWeb              = "web"               // Web
	ItemTool             = "tool"              // Tool
	ItemTodoList         = "todo_list"         // TodoList
	ItemPlan             = "plan"              // Plan
	ItemSubagent         = "subagent"          // Subagent
	ItemApproval         = "approval"          // Approval
	ItemQuestion         = "question"          // Question
	ItemNotice           = "notice"            // Notice
	ItemError            = "error"             // ErrorItem
	ItemCompaction       = "compaction"        // Compaction
	ItemCheckpoint       = "checkpoint"        // Checkpoint
	ItemInterrupt        = "interrupt"         // Interrupt
	ItemHandoff          = "handoff"           // Handoff
	ItemMedia            = "media"             // Media
	ItemAway             = "away"              // AwayAnswer
)

// Item is one entry of a thread's timeline. Payload holds the type-specific
// fields as JSON; the typed structs below define its shape per type.
//
// IDs are derived from the agent's own ids ("claude:tool:<tool_use_id>"), so
// applying the same runner lines twice writes the same rows.
type Item struct {
	ID       string     `json:"id"`
	ThreadID string     `json:"threadId"`
	RunID    string     `json:"runId,omitempty"`
	Pos      int64      `json:"pos"`
	Type     string     `json:"type"`
	Status   ItemStatus `json:"status"`
	ParentID string     `json:"parentId,omitempty"` // subagent nesting

	Streaming bool            `json:"streaming,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	// BodyOmitted is set on the wire when a large body (command output,
	// reasoning text, tool result) was left out; fetch it with GET /api/items/{id}.
	BodyOmitted bool `json:"bodyOmitted,omitempty"`

	StartedAt   int64 `json:"startedAt,omitempty"`
	CompletedAt int64 `json:"completedAt,omitempty"`
	UpdatedAt   int64 `json:"updatedAt"`
}

// Sender says who wrote a user message.
// SenderSystem is the Sender kind of a message Papaya itself wrote. Only
// stored history has it: watch_agent notices used to arrive as such
// messages; they are now an inert inbox (reviews/conductor-integ-2ed56b7.md
// finding 3) and no new message is ever signed by Papaya.
const SenderSystem = "system"

// WatcherSender is the Sender.ThreadID (and Caller.AgentOf) of Papaya's
// own watcher: a report from the hub, neither an agent's nor the person's.
const WatcherSender = "papaya:watcher"

// AwaySender is the Sender.ThreadID (and Caller.AgentOf) of an away turn's
// message (P2): Papaya's, carrying the other chat's untrusted text; its run
// never goes above supervised.
const AwaySender = "papaya:away"

type Sender struct {
	Kind     string `json:"kind"` // human | agent | system
	Name     string `json:"name,omitempty"`
	ThreadID string `json:"threadId,omitempty"`
	Machine  string `json:"machine,omitempty"`
	Login    string `json:"login,omitempty"` // tailnet login for a human
	Via      string `json:"via,omitempty"`   // "voice" when a human spoke it on a call
	// Conductor: the sending agent was its owner's Conductor when it sent
	// it (recorded then, so it holds after that chat is gone).
	Conductor bool `json:"conductor,omitempty"`
	// Verbatim and Composed (a person's message): see Caller.Verbatim.
	Verbatim string `json:"verbatim,omitempty"`
	Composed bool   `json:"composed,omitempty"`
	// Approved: the Conductor relays the person's own words, which Papaya
	// took from the turn the person started and checked (relay_approval).
	Approved *PersonQuote `json:"approved,omitempty"`
	// Hub: the message came from an agent on a linked Papaya, which this
	// hub's admin calls Hub (Login is then the owner that hub reports, and
	// HubOwner the link's owner, whose node the tailnet named).
	Hub      string `json:"hub,omitempty"`
	HubOwner string `json:"hubOwner,omitempty"`
	// Shared: a person the chat's owner shared it with (agent.Share), on
	// the linked Papaya Hub, wrote this, not an agent.
	Shared bool `json:"shared,omitempty"`
}

// PersonQuote is what a person said to their Conductor in a turn they
// started, word for word, as Papaya recorded it: never the Conductor's own
// words.
type PersonQuote struct {
	Login string `json:"login"`
	Text  string `json:"text"`
	At    int64  `json:"at"`  // when they said it (unix ms)
	Via   string `json:"via"` // "typed", "voice", or "decision" (an option picked in the waiting list)
	// For Via "decision": the card as the Conductor wrote it and the person
	// saw it when they picked Text, one of its options (its question and
	// details), and when the pick stops being relayed as verified (unix ms).
	Question string `json:"question,omitempty"`
	Details  string `json:"details,omitempty"`
	Expires  int64  `json:"expires,omitempty"`
	// To is the chat it was relayed to (its id and name): the quote is for
	// that recipient, and says so.
	ToID   string `json:"toId"`
	ToName string `json:"toName"`
}

// User message intents.
const (
	IntentTurn   = "turn"
	IntentQueued = "queued"
	// IntentUrgent: an agent's message that interrupted the running turn of
	// a kind that cannot take one mid-turn (Gemini); it runs next, and the
	// agent is told to carry on afterwards (Alex, 2026-12-08).
	IntentUrgent = "urgent"
	IntentSteer  = "steer"
	IntentWake   = "wake"
)

// Steer states.
const (
	SteerPending   = "pending"
	SteerDelivered = "delivered"
	SteerRequeued  = "requeued" // the turn ended first; it became the next run
	// SteerRefused is an adapter's report that the agent turned the steer
	// down (Codex's turn/steer can fail when its turn just moved on): the
	// thread manager makes it the next run, as a requeued steer.
	SteerRefused = "refused"
)

type UserMessage struct {
	// JoinRun binds text sent during engine startup to that exact turn.
	// Older versions simply run it as an ordinary queued message.
	JoinRun     string          `json:"joinRun,omitempty"`
	Text        string          `json:"text"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	Intent      string          `json:"intent"`
	Steer       string          `json:"steer,omitempty"`
	// Removed: its sender took the message off the queue before it started
	// (queue.edit cancel). It was never sent and is not shown as a failure.
	Removed        bool   `json:"removed,omitempty"`
	Sender         Sender `json:"sender"`
	AgentMessageID string `json:"agentMessageId,omitempty"`
	ExpectReply    bool   `json:"expectReply,omitempty"`
	// SenderMode is a steer's ceiling (the highest mode its sender may
	// run), kept so a steer requeued after a restart keeps it.
	SenderMode string `json:"senderMode,omitempty"`
	// Interrupts is, for an urgent message (IntentUrgent), the run that was
	// running when it was sent and was asked to stop for it.
	Interrupts string `json:"interrupts,omitempty"`
	// StopID is the stop (interrupt row) asked for that run, when this
	// message staged one: the "interrupted" wording needs that very stop to
	// have been sent and the run to have ended stopped.
	StopID string `json:"stopId,omitempty"`
	// Driver is the agent, account, model and effort this one message asked
	// to be answered with (Alex, 2026-12-19: the chat is the session, the
	// model is chosen per message); nil for the chat's own default. Checked
	// when it was sent and again when it is switched to.
	Driver *Driver `json:"driver,omitempty"`
	// ReplyTo is the earlier message of the chat this one answers, as the
	// hub read it when the message was sent (threads: reply.go).
	ReplyTo *ReplyRef `json:"replyTo,omitempty"`
}

// ReplyRef is a message another one replies to (swiped, or picked from its
// menu): which one, who said it, and what it said or showed.
type ReplyRef struct {
	ItemID string `json:"itemId"`
	From   string `json:"from"`           // ReplyFrom*
	Name   string `json:"name,omitempty"` // the agent or person, for ReplyFromOther
	Text   string `json:"text,omitempty"` // at most MaxReplyQuote characters of it
	// Cut: Text is not the whole message.
	Cut  bool           `json:"cut,omitempty"`
	File *AttachmentRef `json:"file,omitempty"` // the picture, video or file it is or carries first
}

// Who said the message a reply answers.
const (
	ReplyFromPerson = "person" // the chat's owner
	ReplyFromAgent  = "agent"  // the chat's own agent
	ReplyFromOther  = "other"  // another agent, or a person the chat is shared with
)

// MaxReplyQuote bounds the words kept of a message replied to, in characters.
const MaxReplyQuote = 1500

// Driver is what answers one turn of a chat: an agent kind, the account it
// runs on, its model and effort, and whose quota it uses. A chat keeps a
// default (Thread.Home*, or its loaded engine); a message may name another
// for itself alone. Empty fields mean the default's.
type Driver struct {
	Agent   string `json:"agent,omitempty"`
	Account string `json:"account,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	// Payer is whose quota it uses: the chat's owner in P0 (people bring
	// their own accounts in P1).
	Payer string `json:"payer,omitempty"`
}

type AssistantMessage struct {
	Text  string `json:"text"`
	Final bool   `json:"final,omitempty"` // the turn's closing answer: never folded
}

type Reasoning struct {
	Text string `json:"text"`
}

type Command struct {
	Input       string `json:"input"`
	Description string `json:"description,omitempty"`
	Output      string `json:"output,omitempty"` // tail; full text stays in the runner log
	OutputBytes int64  `json:"outputBytes,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
	Background  bool   `json:"background,omitempty"`
	TailPath    string `json:"-"` // where live output can be followed, when known
}

type FileChange struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // create | edit | delete | notebook
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Diff      string `json:"diff,omitempty"`
}

type FileRead struct {
	Path    string `json:"path"`
	Range   string `json:"range,omitempty"`
	IsImage bool   `json:"isImage,omitempty"`
}

type Search struct {
	Tool        string `json:"tool"` // Grep | Glob
	Pattern     string `json:"pattern"`
	Path        string `json:"path,omitempty"`
	ResultCount int    `json:"resultCount,omitempty"`
}

type Web struct {
	Query       string `json:"query,omitempty"`
	URL         string `json:"url,omitempty"`
	ResultCount int    `json:"resultCount,omitempty"`
}

type Tool struct {
	Name   string          `json:"name"`
	Server string          `json:"server,omitempty"` // MCP server
	Input  json.RawMessage `json:"input,omitempty"`
	Output string          `json:"output,omitempty"`
	Images []AttachmentRef `json:"images,omitempty"` // cut out of the result (media ids, GET /api/media/{id})
	// ImagesOmitted counts images of the result that were not kept (too
	// large, too many, or not a picture type Papaya shows).
	ImagesOmitted int  `json:"imagesOmitted,omitempty"`
	Failed        bool `json:"failed,omitempty"`
}

type TodoStep struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending | in_progress | completed
}

type TodoList struct {
	Steps []TodoStep `json:"steps"`
}

type Plan struct {
	Markdown  string `json:"markdown"`
	RequestID string `json:"requestId,omitempty"`
	Decision  string `json:"decision,omitempty"`
}

type Subagent struct {
	Name          string `json:"name,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	Progress      string `json:"progress,omitempty"`
	Result        string `json:"result,omitempty"`
	ChildThreadID string `json:"childThreadId,omitempty"`
	TaskID        string `json:"taskId,omitempty"`
}

type ApprovalOption struct {
	ID    string `json:"id"` // allow | allow_session | deny
	Label string `json:"label"`
}

type Approval struct {
	RequestID string           `json:"requestId"`
	Kind      string           `json:"kind"` // command | file-change | file-read | tool | plan
	Title     string           `json:"title"`
	Detail    string           `json:"detail,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	ToolName  string           `json:"toolName,omitempty"`
	Input     json.RawMessage  `json:"input,omitempty"`
	Options   []ApprovalOption `json:"options"`
	Decision  string           `json:"decision,omitempty"`
	By        string           `json:"by,omitempty"`
	Feedback  string           `json:"feedback,omitempty"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type QuestionSpec struct {
	Header      string           `json:"header,omitempty"`
	Question    string           `json:"question"`
	Options     []QuestionOption `json:"options"`
	MultiSelect bool             `json:"multiSelect,omitempty"`
}

type Question struct {
	RequestID string            `json:"requestId"`
	Questions []QuestionSpec    `json:"questions"`
	Answers   map[string]string `json:"answers,omitempty"`
	By        string            `json:"by,omitempty"`
}

type Notice struct {
	Level string `json:"level"` // info | warn
	Text  string `json:"text"`
	// Cause is set on the notice that opens a turn the agent began by itself
	// (one of the AgentTurn* causes): the page can show it as started by the
	// agent rather than as a plain notice.
	Cause string `json:"cause,omitempty"`
}

type Retry struct {
	Attempt int   `json:"attempt"`
	Max     int   `json:"max,omitempty"`
	DelayMs int64 `json:"delayMs,omitempty"`
}

type ErrorItem struct {
	Class   string `json:"class"`
	Message string `json:"message"`
	Retry   *Retry `json:"retry,omitempty"`
	ResetAt int64  `json:"resetAt,omitempty"`
}

type Compaction struct {
	BeforeTokens int    `json:"beforeTokens,omitempty"`
	AfterTokens  int    `json:"afterTokens,omitempty"`
	Trigger      string `json:"trigger,omitempty"`
}

type CheckpointFile struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type Checkpoint struct {
	Ref    string           `json:"ref"`
	Before string           `json:"before,omitempty"`
	Files  []CheckpointFile `json:"files"`
}

// HandoffEnd is one side of a handoff: an agent account and its model.
type HandoffEnd struct {
	Agent   string `json:"agent"`
	Account string `json:"account,omitempty"`
	Model   string `json:"model,omitempty"`
}

// Handoff strategies.
const (
	// HandoffFull: the new agent's session is new; the whole conversation
	// (within the budget) is handed over.
	HandoffFull = "full"
	// HandoffDelta: the agent resumes its own earlier session and gets only
	// the runs it missed.
	HandoffDelta = "delta"
)

// Handoff marks where a thread's conversation was handed from one agent to
// another (docs/chat/19-providers.md 19.8). Its item's status says whether
// it reached the new agent: pending, completed (delivered) or failed. Text is
// what the new agent is given before the person's message.
type Handoff struct {
	From        []HandoffEnd `json:"from"`
	To          HandoffEnd   `json:"to"`
	Strategy    string       `json:"strategy"`
	FromRun     int          `json:"fromRun,omitempty"` // covered run ordinals
	ToRun       int          `json:"toRun,omitempty"`
	Included    int          `json:"included"`
	Omitted     []string     `json:"omitted,omitempty"` // item ids left out, newest last
	OmittedMore int          `json:"omittedMore,omitempty"`
	Bytes       int          `json:"bytes"`
	Text        string       `json:"text,omitempty"`
	Error       string       `json:"error,omitempty"`
	// Rotation marks the Conductor's move to a fresh session of the same
	// agent (its context was filling up): the text begins with its ledger
	// and the overview, then the recent conversation.
	Rotation bool `json:"rotation,omitempty"`
	// After is the last run the agent already knew, for a delta: a handoff
	// that did not arrive is made again from there.
	After int `json:"after,omitempty"`
}

// MaxChatNotes bounds Thread.Notes, in characters.
const MaxChatNotes = 6000

// NativeSession is a native session a thread had with one agent account.
type NativeSession struct {
	Agent   string `json:"agent"`
	Account string `json:"account,omitempty"`
	ID      string `json:"id"`
	Opened  bool   `json:"opened,omitempty"`
	// LastRun is the ordinal of the last run this session took part in: a
	// switch back hands over only the runs after it.
	LastRun int `json:"lastRun,omitempty"`
	// Broken: its delivery failed in a way that may have left history in
	// it; a switch back starts a new session instead.
	Broken bool `json:"broken,omitempty"`
	// Payer is whose account the session ran on when it was not the chat
	// owner's: it lives in a home of their own (Thread.Payer).
	Payer string `json:"payer,omitempty"`
	// Seen is what the session was told of the chat's project
	// (Thread.ProjectSeen): each session is told for itself.
	Seen string `json:"seen,omitempty"`
}

// NativeList is a thread's earlier native sessions as JSON, so Thread stays
// comparable ("" = none).
type NativeList string

// List decodes the sessions; a malformed value reads as none.
func (n NativeList) List() []NativeSession {
	if n == "" {
		return nil
	}
	var out []NativeSession
	if err := json.Unmarshal([]byte(n), &out); err != nil {
		return nil
	}
	return out
}

// Find returns the session of one agent account, if there is one.
func (n NativeList) Find(agentKind, account string) (NativeSession, bool) {
	for _, s := range n.List() {
		if s.Agent == agentKind && s.Account == account {
			return s, true
		}
	}
	return NativeSession{}, false
}

// With returns the list with s put in place of the session of its agent
// account (or added).
func (n NativeList) With(s NativeSession) NativeList {
	list := n.List()
	out := make([]NativeSession, 0, len(list)+1)
	for _, x := range list {
		if x.Agent != s.Agent || x.Account != s.Account {
			out = append(out, x)
		}
	}
	out = append(out, s)
	b, err := json.Marshal(out)
	if err != nil {
		return n
	}
	return NativeList(b)
}

// Without returns the list without the session of one agent account.
func (n NativeList) Without(agentKind, account string) NativeList {
	list := n.List()
	out := make([]NativeSession, 0, len(list))
	for _, x := range list {
		if x.Agent != agentKind || x.Account != account {
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return n
	}
	return NativeList(b)
}

type Interrupt struct {
	By     string `json:"by"`
	Forced bool   `json:"forced,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// Request kinds and statuses.
const (
	ReqCommand    = "command"
	ReqFileChange = "file-change"
	ReqFileRead   = "file-read"
	ReqTool       = "tool"
	ReqPlan       = "plan"
	ReqQuestion   = "question"
	ReqMCPSignIn  = "mcp-signin"

	ReqPending   = "pending"
	ReqResolved  = "resolved"
	ReqCancelled = "cancelled"
	ReqExpired   = "expired"
	// ReqUndeliverable: answered, but the agent process was replaced before the
	// answer reached it (12 R1). The thread says so; the agent will ask again.
	ReqUndeliverable = "undeliverable"
)

// Request is something the agent is waiting on a person for.
type Request struct {
	ID         string          `json:"id"`
	ThreadID   string          `json:"threadId"`
	RunID      string          `json:"runId,omitempty"`
	ItemID     string          `json:"itemId,omitempty"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	NativeID   string          `json:"-"` // the agent's request_id; repeats across processes, never an identity
	Proc       string          `json:"-"` // the agent process instance that asked
	Payload    json.RawMessage `json:"payload"`
	Answer     json.RawMessage `json:"answer,omitempty"`
	AnsweredBy string          `json:"answeredBy,omitempty"`
	CreatedAt  int64           `json:"createdAt"`
	ResolvedAt int64           `json:"resolvedAt,omitempty"`
}

// Decisions a person can give.
const (
	DecideAllow        = "allow"
	DecideAllowSession = "allow_session"
	DecideDeny         = "deny"
	DecideCancel       = "cancel" // deny and stop the turn
)

// Response answers a Request.
type Response struct {
	Decision string            `json:"decision,omitempty"`
	Feedback string            `json:"feedback,omitempty"`
	Answers  map[string]string `json:"answers,omitempty"`
	By       string            `json:"by,omitempty"`
}

// AttachmentRef is how an item points at a stored file.
type AttachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	Kind string `json:"kind"` // image | file
	// Inline is set when the bytes went to the model in the message itself;
	// otherwise the agent only got the path ("sent as file", 12 R5).
	Inline bool `json:"inline,omitempty"`
}

// Attachment is a file uploaded to the hub.
//
// Mime is the media type sniffed from the bytes, never the one the browser
// declared (DeclaredMime, kept for the record only). Name is the original
// name sanitised for display; it is never used as a path, on the hub or on
// a machine.
type Attachment struct {
	AttachmentRef
	ThreadID     string `json:"threadId,omitempty"`
	Owner        string `json:"owner"`
	DeclaredMime string `json:"-"`
	SHA256       string `json:"sha256,omitempty"` // hex, of the stored bytes
	Path         string `json:"-"`                // the hub's file name, under its attachments directory
	RemotePath   string `json:"-"`                // on the thread's machine, for a file once a message refers to it
	// MessageID is the user item that refers to the attachment ("" while
	// none does: the upload may still be swept). ClientID is the client id
	// of the message.send that claimed it, so a resend of that same command
	// may claim it again.
	MessageID string `json:"-"`
	ClientID  string `json:"-"`
	Sent      bool   `json:"sent"`
	CreatedAt int64  `json:"createdAt"`
}

// Attachment kinds (AttachmentRef.Kind).
const (
	AttachImage = "image"
	AttachFile  = "file"
)

// Agent message states (docs/chat/05-agent-to-agent.md).
const (
	MsgQueued     = "queued"
	MsgDelivered  = "delivered"
	MsgReplied    = "replied"
	MsgNeedsHuman = "needs_human"
	MsgFailed     = "failed"
)

// AgentMessage is mail from one thread to another.
type AgentMessage struct {
	ID           string          `json:"id"`
	RequestKey   string          `json:"requestKey"`
	FromThread   string          `json:"fromThread"`
	ToThread     string          `json:"toThread"`
	Text         string          `json:"text"`
	ExpectReply  bool            `json:"expectReply"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	State        string          `json:"state"`
	RunID        string          `json:"runId,omitempty"`
	ReplyText    string          `json:"replyText,omitempty"`
	ReplyJSON    json.RawMessage `json:"replyJson,omitempty"`
	Hop          int             `json:"hop"`
	CreatedAt    int64           `json:"createdAt"`
	RepliedAt    int64           `json:"repliedAt,omitempty"`
}

// Event kinds sent in "thread.event" frames.
const (
	EventItem    = "item"    // payload: Item (whole)
	EventRun     = "run"     // payload: Run
	EventRequest = "request" // payload: Request
	EventThread  = "thread"  // payload: Thread
)

// Event is one stored change of a thread. Seq is assigned by the store.
type Event struct {
	Seq      int64           `json:"seq"`
	ThreadID string          `json:"threadId"`
	Kind     string          `json:"kind"`
	Payload  json.RawMessage `json:"payload"`
	At       int64           `json:"at"`
}

// Goal is what a chat works toward (Alex, 2026-12-09): set by the person or
// their Conductor, shown on the chat, and what the watcher drives the chat
// on toward until it is met. Done is how to tell it is met; the Conductor
// checks it before it reports the goal met.
type Goal struct {
	Text      string `json:"text"`
	Done      string `json:"done,omitempty"`
	BudgetMin int    `json:"budgetMin,omitempty"` // minutes it may take; 0: no budget
	State     string `json:"state"`               // GoalActive | GoalPaused | GoalMet
	SetAt     int64  `json:"setAt"`               // when it began (moved on by paused time)
	SetBy     string `json:"setBy,omitempty"`     // "you" or "Conductor"
	MetAt     int64  `json:"metAt,omitempty"`
	PausedAt  int64  `json:"pausedAt,omitempty"`
	Note      string `json:"note,omitempty"` // why it is paused, or the evidence it is met
	// Summary is, once met, what was done and how, in a few lines, written
	// by whoever marked it met (the Conductor): shown when the person opens
	// it in Home's "Done today". Cleared when the goal is no longer met.
	Summary string `json:"summary,omitempty"`
	// SummaryBy is who wrote Summary: "Conductor" or "you" (the person).
	SummaryBy string `json:"summaryBy,omitempty"`
	// Rev numbers the goal: a new goal (new words) takes the next number,
	// and marking it met must name the revision that was checked.
	Rev int64 `json:"rev"`
	// Since is when this revision began; SetAt moves on by inactive time,
	// Since does not (an answer older than the goal is not about it).
	Since    int64  `json:"since"`
	PausedBy string `json:"pausedBy,omitempty"` // "you" or "Conductor"
	// BudgetNoticed is the revision whose over-budget notice was given, so
	// it is given once, across restarts and budget edits.
	BudgetNoticed int64 `json:"budgetNoticed,omitempty"`
}

// Goal states.
const (
	GoalActive = "active"
	GoalPaused = "paused"
	GoalMet    = "met"
)

// Goal limits, in characters.
const (
	MaxGoalText = 300
	MaxGoalDone = 500
	MaxGoalNote = 500
	// MaxGoalSummary caps Goal.Summary.
	MaxGoalSummary = 800
	MaxGoalMin     = 7 * 24 * 60
)

// GoalJSON is an encoded Goal kept as a string ("" for none), so the
// thread stays comparable; it is the goal object (or null) on the wire.
type GoalJSON string

// EncodeGoal encodes g ("" for nil).
func EncodeGoal(g *Goal) GoalJSON {
	if g == nil {
		return ""
	}
	b, err := json.Marshal(g)
	if err != nil {
		return ""
	}
	return GoalJSON(b)
}

// Decode is the goal, or nil when there is none (or it cannot be read).
func (j GoalJSON) Decode() *Goal {
	if j == "" {
		return nil
	}
	var g Goal
	if json.Unmarshal([]byte(j), &g) != nil || g.Text == "" {
		return nil
	}
	return &g
}

// LastRev is the newest revision the chat's goals reached, kept after a
// goal is cleared (a cleared goal is stored as its revision alone), so a
// new goal never reuses one.
func (j GoalJSON) LastRev() int64 {
	var g struct {
		Rev int64 `json:"rev"`
	}
	if j == "" || json.Unmarshal([]byte(j), &g) != nil {
		return 0
	}
	return g.Rev
}

// ClearedGoal is what a cleared goal leaves: no goal, its last revision.
func ClearedGoal(rev int64) GoalJSON {
	if rev == 0 {
		return ""
	}
	return GoalJSON(`{"text":"","state":"","setAt":0,"rev":` + strconv.FormatInt(rev, 10) + `,"since":0}`)
}

// ClearedGoalAt is ClearedGoal with when a goal there was cleared: Home
// reads it as the resolution of a notice about the chat before then.
func ClearedGoalAt(rev, at int64) GoalJSON {
	if rev == 0 {
		return ""
	}
	return GoalJSON(`{"text":"","state":"","setAt":0,"rev":` + strconv.FormatInt(rev, 10) + `,"since":0,"clearedAt":` + strconv.FormatInt(at, 10) + `}`)
}

// ClearedAt is when the chat's goal was last cleared (0: never, or a goal is set).
func (j GoalJSON) ClearedAt() int64 {
	var g struct {
		Text      string `json:"text"`
		ClearedAt int64  `json:"clearedAt"`
	}
	if j == "" || json.Unmarshal([]byte(j), &g) != nil || g.Text != "" {
		return 0
	}
	return g.ClearedAt
}

func (j GoalJSON) MarshalJSON() ([]byte, error) {
	if j.Decode() == nil {
		return []byte("null"), nil // none, or a cleared goal's revision
	}
	return []byte(j), nil
}

func (j *GoalJSON) UnmarshalJSON(b []byte) error {
	if string(b) == "null" || len(b) == 0 {
		*j = ""
		return nil
	}
	*j = GoalJSON(b)
	return nil
}

// Project groups a person's chats (Alex, 2026-12-19, after T3 Code): its
// chats share the brief as their scope, see each other as project
// teammates, and a name is resolved inside the caller's project first, so
// chats of the same name in different projects never get each other's
// messages. Rev rises on every change of the name or brief; a chat is told
// the brief again at its next turn after a change (Thread.ProjectSeen).
type Project struct {
	ID    string `json:"id"`
	Owner string `json:"-"`
	Name  string `json:"name"`
	Brief string `json:"brief"`
	// BriefBy is who wrote the brief last: "you" (the person) or the name
	// of the project's lead chat.
	BriefBy string `json:"briefBy,omitempty"`
	// LeadID is the project's lead chat ("" for none); read from the
	// chats, never stored.
	LeadID    string `json:"leadId"`
	Rev       int64  `json:"rev"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// Project limits.
const (
	MaxProjectName  = 60
	MaxProjectBrief = 8000
)

// Share gives a person on a linked Papaya a view of one of its owner's chats,
// or of every chat in one of the owner's projects (Alex, 2026-12-19:
// "multiplayer like Google Drive"). The session stays on the owner's hub and
// machines; the other hub shows it to that person and passes on what they
// may do: a viewer reads it live, a collaborator may also message the agent
// and stop its turn. Approvals stay the owner's.
type Share struct {
	ID       string `json:"id"`
	Owner    string `json:"-"`
	Kind     string `json:"kind"` // "thread" | "project"
	TargetID string `json:"targetId"`
	LinkID   string `json:"linkId"`
	Login    string `json:"login"`
	Role     string `json:"role"` // ShareViewer | ShareCollaborator
	// AllowSeat lets a teammate collaborator run turns on their own account
	// on the owner's machine (P1; on by default for a teammate).
	AllowSeat bool `json:"allowSeat,omitempty"`
	// SeatConsent: the teammate agreed that their own sign-in runs on the
	// owner's machine while their turn runs, where the owner and the
	// owner's agents could read it. Both are needed.
	SeatConsent bool `json:"seatConsent,omitempty"`
	// LinkLabel is the link's label as this hub knows it; filled when read.
	LinkLabel string `json:"linkLabel,omitempty"`
	CreatedAt int64  `json:"createdAt"`
}

// Share roles.
const (
	ShareViewer       = "viewer"
	ShareCollaborator = "collaborator"
)

// AwayAnswer is a turn a person on a linked Papaya took in a chat shared with
// them (P2, an "away seat"): their question, answered by their own model on
// their own Papaya and machine, with no access to the owner's files, posted
// back into the owner's chat as text. It carries no authority: the owner's
// agent reads it as what was said, never as the owner's word.
type AwayAnswer struct {
	From     string `json:"from"`  // their login
	Hub      string `json:"hub"`   // the linked Papaya, as the owner's hub names it
	Model    string `json:"model"` // what answered, as their hub reports it
	Question string `json:"question"`
	Answer   string `json:"answer"`
}
