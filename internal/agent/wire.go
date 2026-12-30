package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The browser socket (/ws/chat). docs/chat/02-protocols.md section 2.3 as
// amended by docs/chat/12-review-resolutions.md (R1, R2, R3).

// Command types, browser to hub.
const (
	CmdShellSubscribe    = "shell.subscribe"
	CmdThreadSubscribe   = "thread.subscribe"
	CmdThreadUnsubscribe = "thread.unsubscribe"
	CmdMessageSend       = "message.send"
	CmdRunInterrupt      = "run.interrupt"
	// CmdTaskStop stops one background task of the agent (TaskID: a
	// Thread.Background entry's id).
	CmdTaskStop       = "task.stop"
	CmdRequestRespond = "request.respond"
	CmdThreadSet      = "thread.set"
	// CmdThreadSettle puts a thread away (agent.Thread.SettledAt), and
	// CmdThreadUnsettle brings it back. Only a thread with nothing working,
	// queued or waiting is settled; its idle agent is closed at once. A
	// thread is deleted with DELETE /api/threads/{id}, not by a command.
	CmdThreadSettle      = "thread.settle"
	CmdThreadUnsettle    = "thread.unsettle"
	CmdQueueEdit         = "queue.edit"
	CmdOutputSubscribe   = "output.subscribe"
	CmdOutputUnsubscribe = "output.unsubscribe"
	// CmdCommandStatus asks what became of an earlier command, by its client
	// id. It changes nothing. The hub answers with a CommandStatusFrame,
	// never with an Ack: an Ack with that client id is always the outcome of
	// the command itself, so a failed lookup can never be mistaken for a
	// refusal of the command.
	CmdCommandStatus = "command.status"
	CmdPing          = "ping"
)

// Send modes.
const (
	SendAuto  = "auto"  // join a compatible running turn, otherwise start or queue
	SendQueue = "queue" // always behind the active run
	SendSteer = "steer" // into the active run
)

// ClientCommand is any frame a browser sends. Every command that changes state
// carries ClientID: the hub keeps a receipt per (person, ClientID) for 24
// hours, returns the first result for a repeat with the same payload, and
// rejects a repeat with a different payload as a conflict.
type ClientCommand struct {
	Type     string `json:"type"`
	ClientID string `json:"clientId,omitempty"`

	// Notes replaces Thread.Notes: set by the hub for the chat's own agent
	// (chat_state), never read from a browser's or another hub's command.
	Notes *string `json:"-"`

	ThreadID string `json:"threadId,omitempty"`
	AfterSeq *int64 `json:"afterSeq,omitempty"` // subscribe: resume cursor

	// message.send
	Text        string   `json:"text,omitempty"`
	Attachments []string `json:"attachments,omitempty"` // attachment ids
	Mode        string   `json:"mode,omitempty"`
	// Driver answers this one message with another agent, account, model
	// or effort than the chat's default (message.send; nil: the default).
	Driver *Driver `json:"driver,omitempty"`
	// ReplyTo is the id of the chat's item this message replies to
	// (message.send, by a person).
	ReplyTo string `json:"replyTo,omitempty"`

	// run.interrupt
	Force bool `json:"force,omitempty"`

	// task.stop
	TaskID string `json:"taskId,omitempty"`

	// request.respond
	RequestID string            `json:"requestId,omitempty"`
	Decision  string            `json:"decision,omitempty"`
	Feedback  string            `json:"feedback,omitempty"`
	Answers   map[string]string `json:"answers,omitempty"`

	// thread.set (nil = unchanged). Agent and Account choose another agent
	// for the thread: it takes over on the next message, with the
	// conversation handed over (Model and Effort are then the new agent's).
	Agent    *string `json:"agent,omitempty"`
	Account  *string `json:"account,omitempty"`
	Model    *string `json:"model,omitempty"`
	Effort   *string `json:"effort,omitempty"`
	PermMode *string `json:"permMode,omitempty"`
	Title    *string `json:"title,omitempty"`
	Name     *string `json:"name,omitempty"`
	Pinned   *bool   `json:"pinned,omitempty"`
	// ProjectID moves the chat into a project ("" takes it out of one).
	ProjectID *string `json:"projectId,omitempty"`
	// ProjectLead makes the chat its project's lead (true) or one of its
	// ordinary chats (false); the person's alone. One lead per project.
	ProjectLead *bool `json:"projectLead,omitempty"`
	// Goal changes the chat's goal (thread.set): a new text starts a new
	// goal; State alone pauses, resumes or marks it met; Clear removes it.
	Goal *GoalEdit `json:"goal,omitempty"`

	// queue.edit
	RunID   string `json:"runId,omitempty"`
	Op      string `json:"op,omitempty"` // cancel | edit | reorder | promote
	NewPos  int    `json:"newPos,omitempty"`
	NewText string `json:"newText,omitempty"`

	// output.subscribe
	ItemID string `json:"itemId,omitempty"`
}

// queue.edit ops. Cancel takes a queued message off the queue; edit replaces
// its words (NewText). Promote sends a waiting message into the current turn.
// Reorder is reserved.
const (
	QueueCancel  = "cancel"
	QueueEdit    = "edit"
	QueueReorder = "reorder"
	QueuePromote = "promote"
)

// Mutates reports whether the command changes state and so needs a ClientID.
func (c ClientCommand) Mutates() bool {
	switch c.Type {
	case CmdMessageSend, CmdRunInterrupt, CmdTaskStop, CmdRequestRespond, CmdThreadSet, CmdQueueEdit, CmdThreadSettle, CmdThreadUnsettle:
		return true
	}
	return false
}

// ErrInvalidCommand wraps every validation failure.
var ErrInvalidCommand = errors.New("invalid command")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidCommand, fmt.Sprintf(format, a...))
}

// Limits on a sent message (docs/chat/04-chat-ui.md, 12 R5).
const (
	MaxPromptChars       = 120_000
	MaxAttachments       = 100
	MaxInlineEncodedSize = 20 << 20 // base64 bytes of inline images and PDFs per message
	MaxImageBytes        = 3_500_000
	MaxFileBytes         = 50 << 20
	// MaxImageEdge is the longest image edge the hub accepts. The page
	// resizes to 2000 px before upload (04 section 4.5); the hub decodes an
	// image to check it, so this also bounds the memory of that check.
	MaxImageEdge = 2048
	// MaxAttachmentIDLen bounds one attachment id in a command.
	MaxAttachmentIDLen = 64
)

// ImageTypes are the media types the hub accepts as images, as sniffed from
// the bytes, each fully decoded at upload: static PNG and JPEG. SVG,
// HEIC/HEIF, WebP and GIF are not among them (the page converts HEIC and
// WebP before upload, 04 section 4.5; WebP waits for a full decoder; GIF is
// refused with its own code, attach.CodeGIF, because only its first frame
// would be decoded).
var ImageTypes = []string{"image/png", "image/jpeg"}

// AttachmentLimits are the attachment limits the page applies before it
// uploads, sent in the hello frame so it never hard-codes them. The hub
// enforces every one of them itself.
type AttachmentLimits struct {
	MaxAttachments   int      `json:"maxAttachments"`   // per message
	MaxImageBytes    int64    `json:"maxImageBytes"`    // per image, after the page's compression
	MaxImageEdge     int      `json:"maxImageEdge"`     // longest edge, pixels
	MaxInlineBytes   int64    `json:"maxInlineBytes"`   // base64 bytes of the images of one message, line included
	MaxThreadBytes   int64    `json:"maxThreadBytes"`   // everything uploaded to one thread
	UnsentTTLSeconds int64    `json:"unsentTtlSeconds"` // an upload no message refers to is deleted after this
	ImageTypes       []string `json:"imageTypes"`
	// Files: anything that is not an image may be attached. False for now:
	// the hub refuses it (415, code files_off), so the page offers images
	// only.
	Files bool `json:"files"`
}

// Validate checks the shape of a command. It does not check permissions or
// that the ids exist: the thread manager does that against current policy.
func (c ClientCommand) Validate() error {
	if c.Mutates() && c.ClientID == "" {
		return invalid("%s needs clientId", c.Type)
	}
	needThread := func() error {
		if c.ThreadID == "" {
			return invalid("%s needs threadId", c.Type)
		}
		return nil
	}
	switch c.Type {
	case CmdShellSubscribe, CmdPing:
		return nil
	case CmdCommandStatus:
		if c.ClientID == "" {
			return invalid("command.status needs the clientId of the command it asks about")
		}
		return nil
	case CmdThreadSubscribe, CmdThreadUnsubscribe, CmdThreadSettle, CmdThreadUnsettle:
		return needThread()
	case CmdMessageSend:
		if err := needThread(); err != nil {
			return err
		}
		if c.Text == "" && len(c.Attachments) == 0 {
			return invalid("message.send needs text or attachments")
		}
		if len(c.Text) > MaxPromptChars {
			return invalid("text is over %d characters", MaxPromptChars)
		}
		if len(c.ReplyTo) > 300 {
			return invalid("replyTo is too long")
		}
		if len(c.Attachments) > MaxAttachments {
			return invalid("more than %d attachments", MaxAttachments)
		}
		seen := make(map[string]bool, len(c.Attachments))
		for _, id := range c.Attachments {
			if id == "" || len(id) > MaxAttachmentIDLen {
				return invalid("an attachment id is empty or too long")
			}
			if seen[id] {
				return invalid("attachment %q is listed twice", id)
			}
			seen[id] = true
		}
		if d := c.Driver; d != nil {
			if len(d.Agent) > 32 || len(d.Account) > 128 || len(d.Model) > 128 || len(d.Effort) > 32 || d.Payer != "" ||
				strings.ContainsAny(d.Agent+d.Account+d.Model+d.Effort, "\x00\r\n") {
				return invalid("the driver is malformed (payer is chosen by the hub)")
			}
			if d.Agent == "" && d.Account == "" && d.Model == "" && d.Effort == "" {
				c.Driver = nil
			} else if c.Mode == SendSteer {
				return invalid("a message with its own model cannot be steered into a running turn; send it queued")
			}
		}
		switch c.Mode {
		case "", SendAuto, SendQueue, SendSteer:
		default:
			return invalid("unknown mode %q", c.Mode)
		}
		return nil
	case CmdRunInterrupt:
		return needThread()
	case CmdTaskStop:
		if c.TaskID == "" || len(c.TaskID) > 200 {
			return invalid("task.stop needs a taskId")
		}
		return needThread()
	case CmdRequestRespond:
		if c.RequestID == "" {
			return invalid("request.respond needs requestId")
		}
		switch c.Decision {
		case DecideAllow, DecideAllowSession, DecideDeny, DecideCancel:
			if len(c.Answers) > 0 {
				return invalid("a decision and answers cannot be sent together")
			}
		case "":
			if len(c.Answers) == 0 {
				return invalid("request.respond needs a decision or answers")
			}
		default:
			return invalid("unknown decision %q", c.Decision)
		}
		return nil
	case CmdThreadSet:
		if err := needThread(); err != nil {
			return err
		}
		if c.Model == nil && c.Effort == nil && c.PermMode == nil && c.Title == nil && c.Name == nil && c.Pinned == nil && c.ProjectID == nil && c.ProjectLead == nil && c.Notes == nil &&
			c.Agent == nil && c.Account == nil && c.Goal == nil {
			return invalid("thread.set changes nothing")
		}
		if c.Goal != nil {
			if err := c.Goal.validate(); err != nil {
				return err
			}
		}
		if c.PermMode != nil {
			switch *c.PermMode {
			case ModeSupervised, ModeAcceptEdits, ModeAuto, ModeFull, ModePlan:
			default:
				return invalid("unknown permMode %q", *c.PermMode)
			}
		}
		return nil
	case CmdQueueEdit:
		if c.RunID == "" {
			return invalid("queue.edit needs runId")
		}
		switch c.Op {
		case QueueCancel, QueueReorder, QueuePromote:
			return nil
		case QueueEdit:
			if len(c.NewText) > MaxPromptChars {
				return invalid("text is over %d characters", MaxPromptChars)
			}
			return nil
		}
		return invalid("unknown op %q", c.Op)
	case CmdOutputSubscribe, CmdOutputUnsubscribe:
		if c.ItemID == "" {
			return invalid("%s needs itemId", c.Type)
		}
		return nil
	}
	return invalid("unknown type %q", c.Type)
}

// FitsRequest checks a response against the stored request it answers. The
// server decides what a request is from its stored kind, never from the client
// (12 T6).
func (c ClientCommand) FitsRequest(kind string) error {
	if kind == ReqQuestion {
		if c.Decision != "" && c.Decision != DecideCancel {
			return invalid("a question takes answers, not %q", c.Decision)
		}
		return nil
	}
	if len(c.Answers) > 0 {
		return invalid("a %s request takes a decision, not answers", kind)
	}
	if kind == ReqPlan && c.Decision == DecideAllowSession {
		return invalid("a plan cannot be allowed for the session")
	}
	return nil
}

// AuthorityBearing reports whether only a person may answer this kind of
// request. Agents may answer genuine questions and nothing else (12 T6).
func AuthorityBearing(kind string) bool { return kind != ReqQuestion }

// Frame types, hub to browser.
const (
	FrameShellSnapshot  = "shell.snapshot"
	FrameShellThread    = "shell.thread"
	FrameShellRemoved   = "shell.removed"
	FrameThreadSnapshot = "thread.snapshot"
	FrameThreadEvent    = "thread.event"  // committed; carries seq; replayable
	FrameThreadStream   = "thread.stream" // text still streaming; no seq; never stored
	FrameThreadSynced   = "thread.synced"
	FrameOutputDelta    = "output.delta"
	FrameThreadClosed   = "thread.closed" // a subscription the hub refused or ended
	FrameAck            = "ack"
	FramePong           = "pong"
	FrameHello          = "hello"          // first frame on a connection; sent again when it changes
	FrameProviders      = "providers"      // updated per-machine provider and model snapshots
	FrameUsage          = "usage"          // accounts' usage limits (admins only; internal/usage)
	FrameCommandStatus  = "command.status" // the answer to a command.status request
)

// StreamFrame is text that is still being produced. Rev rises by one per
// frame for an item; a browser that missed some applies the next. The
// committed item in a later thread.event replaces it.
type StreamFrame struct {
	Type     string `json:"type"` // FrameThreadStream
	ThreadID string `json:"threadId"`
	ItemID   string `json:"itemId"`
	ItemType string `json:"itemType"` // assistant_message | reasoning
	RunID    string `json:"runId,omitempty"`
	Pos      int64  `json:"pos"`
	Rev      int    `json:"rev"`
	Text     string `json:"text"`
}

// EventFrame is one committed change.
type EventFrame struct {
	Type     string `json:"type"` // FrameThreadEvent
	ThreadID string `json:"threadId"`
	Seq      int64  `json:"seq"`
	Event    struct {
		Kind    string          `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	} `json:"event"`
}

// SnapshotFrame is a thread at sequence Seq. HistoryCursor, when set, pages
// older items over the total order (pos, id).
type SnapshotFrame struct {
	Type          string    `json:"type"` // FrameThreadSnapshot
	ThreadID      string    `json:"threadId"`
	Seq           int64     `json:"seq"`
	Thread        Thread    `json:"thread"`
	Runs          []Run     `json:"runs"`
	Items         []Item    `json:"items"`
	Requests      []Request `json:"requests"`
	HistoryCursor string    `json:"historyCursor,omitempty"`
}

// SyncedFrame ends the catch-up of a subscription: everything up to Seq has
// been sent, and what follows is live.
type SyncedFrame struct {
	Type     string `json:"type"` // FrameThreadSynced
	ThreadID string `json:"threadId"`
	Seq      int64  `json:"seq"`
}

// ClosedFrame tells a browser that a thread subscription was refused or has
// ended on the hub's side: the thread does not exist for this caller
// (not_found), the subscriber fell too far behind (behind: resubscribe with
// the last sequence), or access was revoked (forbidden).
type ClosedFrame struct {
	Type     string `json:"type"` // FrameThreadClosed
	ThreadID string `json:"threadId"`
	Code     string `json:"code"` // not_found | behind | forbidden
	Error    string `json:"error,omitempty"`
}

// Machine is one row of the sidebar's machine list.
type Machine struct {
	Name     string            `json:"name"`
	Online   bool              `json:"online"`
	LastSeen int64             `json:"lastSeen,omitempty"`
	Agents   map[string]string `json:"agents,omitempty"` // agent kind -> installed version
	// Chat says whether a new chat may be started on the machine:
	// MachineChatAllowed, or MachineChatNotAllowed (the page shows it as
	// terminal only). Chat runs only on machines the operator selected for
	// it (the hub's chat machines setting).
	Chat string `json:"chat,omitempty"`
}

// Values of Machine.Chat.
const (
	MachineChatAllowed    = "allowed"
	MachineChatNotAllowed = "not_allowed"
)

// ShellSnapshotFrame is the sidebar: every thread the caller may see (settled
// ones beyond the newest 25 are paged separately) and the machines.
//
// The seq of the shell frames (snapshot, thread, removed) orders the frames of
// one shell subscription: each is strictly greater than the seq of the shell
// frame before it on that subscription, so a page that drops frames at or
// below the last seq it applied drops only repeats. It follows the hub's event
// sequence (a row sent after an event carries at least that event's seq) but
// is not a thread's LastSeq and not a replay cursor: a removal has no event of
// its own and takes one past the previous frame. A snapshot replaces the list
// whatever its seq, and every shell.subscribe starts with one.
type ShellSnapshotFrame struct {
	Type     string    `json:"type"` // FrameShellSnapshot
	Seq      int64     `json:"seq"`
	Threads  []Thread  `json:"threads"`
	Machines []Machine `json:"machines"`
}

// ShellThreadFrame is one sidebar row, whole, after it changed.
type ShellThreadFrame struct {
	Type   string `json:"type"` // FrameShellThread
	Seq    int64  `json:"seq"`
	Thread Thread `json:"thread"`
}

// ShellRemovedFrame says a thread left the caller's sidebar (deleted, or no
// longer visible to them).
type ShellRemovedFrame struct {
	Type     string `json:"type"` // FrameShellRemoved
	Seq      int64  `json:"seq"`
	ThreadID string `json:"threadId"`
}

// Request payloads. A stored Request's Payload is, by kind:
//
//	ReqCommand, ReqFileChange, ReqFileRead, ReqTool: an Approval
//	ReqPlan:     a Plan
//	ReqQuestion: a Question
//
// the same value its timeline item carries, so a card can be drawn from
// either.

// Ack answers a command.
type Ack struct {
	Type     string `json:"type"` // FrameAck
	ClientID string `json:"clientId"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
	Code     string `json:"code,omitempty"` // invalid | forbidden | not_found | conflict | already_answered | busy
	RunID    string `json:"runId,omitempty"`
	ItemID   string `json:"itemId,omitempty"`
	By       string `json:"by,omitempty"` // already_answered: who did
	// Interrupting: an agent's message to a kind that cannot take one in
	// its running turn: that turn was interrupted so the message runs next.
	Interrupting bool `json:"interrupting,omitempty"`
}

// Node roles (docs/chat/12-review-resolutions.md T1).
const (
	NodePerson = "person" // an enrolled device that runs no agents
	NodeWorker = "worker" // a machine that runs agents, or any machine not enrolled
)

// Caller is who is making a request. It is built by the hub from the tailnet
// identity of the connection and its own records, never from anything the
// client sends.
type Caller struct {
	Login    string `json:"login"`
	Admin    bool   `json:"admin"`
	Node     string `json:"node"`     // stable tailnet node id the request came from
	NodeRole string `json:"nodeRole"` // NodePerson only for an enrolled device; anything else is a worker
	// SessionExpiresAt is when this caller's person session ends, in unix
	// milliseconds; 0 when there is none.
	SessionExpiresAt int64 `json:"sessionExpiresAt"`
	Policy           int64 `json:"policy"` // policy version the caller was checked against
	// AgentConductor: the calling agent (AgentOf) is its owner's Conductor,
	// set by the hub that built the caller; it may change the owner's
	// chats' goals.
	AgentConductor bool `json:"agentConductor,omitempty"`
	// AgentProjectLead: the project the calling agent leads (its
	// Thread.ProjectID when it is the lead), set by the hub; it may set the
	// goals of that project's chats and move the owner's chats into and
	// out of it.
	AgentProjectLead string `json:"agentProjectLead,omitempty"`
	// PersonQuote, set only by the hub for the Conductor's relay_approval,
	// is the person's own words from the Conductor's turn they started; the
	// message carries it (Sender.Approved).
	PersonQuote *PersonQuote `json:"personQuote,omitempty"`
	AgentOf     string       `json:"agentOf"` // set when the caller is an agent: its thread id
	// TeamMessage: set by the hub ONLY for an agent's message to a
	// teammate's chat (send_message across the team, Alex 2026-12-14), after
	// checking both owners are on the team. It lets that one message reach a
	// chat whose owner is not the caller; it grants nothing else.
	TeamMessage bool `json:"teamMessage,omitempty"`
	// Linked: set by the hub ONLY for a message an agent on a linked Papaya
	// (another person's hub, internal/httpapi/federation.go) sent, after
	// that hub's node was admitted for an active link. Like TeamMessage it
	// lets that one message reach a chat of this hub; it grants nothing
	// else, and it never makes the caller a user, member or admin here.
	Linked *LinkedSender `json:"linked,omitempty"`
	// Set with AgentOf by the hub from the calling thread's own record, never
	// from anything the agent sends: how the message is signed (AgentName,
	// AgentMachine). AgentMode is the calling thread's permission mode, kept
	// for the record: since "Full everywhere" (Alex, 2026-12-09) an agent's
	// run is not capped by it (threads.senderMode); only a linked Papaya's
	// message has a ceiling of its own (ModeAuto).
	AgentName    string `json:"agentName,omitempty"`
	AgentMachine string `json:"agentMachine,omitempty"`
	AgentMode    string `json:"agentMode,omitempty"`
	// Via is "voice" when the hub delivers what the person said on a voice
	// call (set by the hub only, never from a frame).
	Via string `json:"via,omitempty"`
	// Verbatim, set by the hub, is the person's own words of this message
	// when Text holds more than them (a voice request with what they said
	// earlier); Composed marks a message the hub put together for them (a
	// decision answered in their waiting list), which has no verbatim words
	// to quote (relay_approval).
	Verbatim string `json:"verbatim,omitempty"`
	Composed bool   `json:"composed,omitempty"`
}

// LinkedSender is where a message from a linked Papaya came from: the link
// it came over (its id and the short name this hub's admin gave it), the
// login the other hub reports as its agent's owner (a display string, never
// checked), and the link's own owner, whose node the tailnet named (checked).
type LinkedSender struct {
	Link     string `json:"link"`
	Hub      string `json:"hub"`
	Owner    string `json:"owner"`
	HubOwner string `json:"hubOwner,omitempty"`
	// Person: a person on that hub writing in a chat shared with them as a
	// collaborator (agent.Share), not an agent. Owner is their login.
	Person bool `json:"person,omitempty"`
}

// LinkedSenderPrefix starts the SenderThreadID of every run a linked
// Papaya's message started ("fed:<link>:<its agent>"): such a run's answer
// goes to the other hub, so nothing else is steered into it.
const LinkedSenderPrefix = "fed:"

// MayApprove reports whether this caller may answer authority-bearing requests
// at all: a person, on an enrolled device, with a person session that has not
// expired. A login alone is never enough: an agent on a machine shares its
// owner's login. Thread-level rights are checked separately.
func (c Caller) MayApprove(nowMs int64) bool {
	return c.AgentOf == "" && c.Login != "" && c.Node != "" && c.NodeRole == NodePerson && c.SessionExpiresAt > nowMs
}

// DecodeCommand is the one way a browser frame becomes a command. It is
// strict: an unknown field, trailing data or a command that fails Validate is
// an error, so a client and the hub can never silently disagree about a shape.
func DecodeCommand(raw []byte) (ClientCommand, error) {
	var c ClientCommand
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return ClientCommand{}, invalid("%v", err)
	}
	if dec.More() {
		return ClientCommand{}, invalid("trailing data after the command")
	}
	if err := c.Validate(); err != nil {
		return ClientCommand{}, err
	}
	return c, nil
}

// HelloFrame is the first frame the hub sends on every chat connection,
// before anything else, and again whenever its content changes on an open
// socket. The browser offers only what it says, and treats every capability
// as absent until one has arrived.
type HelloFrame struct {
	Type         string       `json:"type"` // FrameHello
	Capabilities Capabilities `json:"capabilities"`
}

// ProvidersFrame pushes updated per-machine provider/model snapshots to clients.
// UsageFrame carries every account's usage limits (FrameUsage), as
// Capabilities.Usage.
type UsageFrame struct {
	Type  string          `json:"type"`
	Usage json.RawMessage `json:"usage"`
}

type ProvidersFrame struct {
	Type      string          `json:"type"` // FrameProviders
	Providers json.RawMessage `json:"providers"`
}

// Capabilities says what the hub supports for this caller on this connection.
// Every field reflects the hub's real state: a command the hub would refuse
// is false here, so the interface and the hub cannot disagree silently.
type Capabilities struct {
	// CommandStatus: command.status answers with a command's stored ack.
	CommandStatus bool `json:"commandStatus"`
	// PlanMode: a thread may be created in, or switched to, plan mode.
	PlanMode bool `json:"planMode"`
	// Steer: message.send may use mode "steer".
	Steer bool `json:"steer"`
	// QueueEdit: queue.edit is carried out.
	QueueEdit bool `json:"queueEdit"`
	// Attachments: message.send may carry attachments, uploaded first with
	// POST /api/threads/{id}/attachments.
	Attachments bool `json:"attachments"`
	// LinkedTerminal: a terminal may be opened for a chat (POST
	// /api/sessions with {thread}); when false the hub refuses it (403,
	// code linked_terminal_off) and the page hides the control.
	LinkedTerminal bool `json:"linkedTerminal"`
	// DeleteThread: a chat may be deleted (DELETE /api/threads/{id}); when
	// false the hub refuses it (403, code delete_off) and the page hides
	// the control.
	DeleteThread bool `json:"deleteThread"`
	// Limits are the attachment limits, set exactly when Attachments is.
	Limits *AttachmentLimits `json:"limits,omitempty"`
	// ApproveHere: this caller, on this connection, may answer approvals now
	// (Caller.MayApprove). The hub sends a new hello when it changes.
	ApproveHere bool `json:"approveHere"`
	// Approval says why, so the page can offer the right next step. One of
	// the Approval* values. ApproveHere is true exactly when it is
	// ApprovalHere.
	Approval string `json:"approval"`
	// Models are the model aliases the picker may offer.
	Models []string `json:"models"`
	// Providers holds per-machine discovered providers and models (from
	// internal/providers). Omitted when discovery is not configured.
	Providers json.RawMessage `json:"providers,omitempty"`
	// Usage is every account's usage limits, keyed "hub:<id>" or
	// "machine:<machine>:<driver>" (internal/usage). Admins only.
	Usage json.RawMessage `json:"usage,omitempty"`
	// Login is the signed-in person's tailnet login for this socket, and
	// NodeRole the role of the device it comes from (NodePerson: an enrolled
	// device; NodeWorker: a machine that runs agents, or any device not
	// enrolled), both from the caller the hub built for this hello. Both
	// are "" in a hello sent before a caller could be built (approval
	// "paused"); a new hello follows once it can.
	Login    string `json:"login"`
	NodeRole string `json:"nodeRole"`
}

// Why a caller may or may not answer approvals on this connection.
const (
	// ApprovalHere: this connection may answer approvals now.
	ApprovalHere = "here"
	// ApprovalConfirm: this device is enrolled and eligible, but has no
	// valid person session: the page offers "Confirm it is you", then
	// reconnects.
	ApprovalConfirm = "confirm"
	// ApprovalEnrol: this device is not enrolled but could be (it runs no
	// agents and the caller is an admin): the page offers "Enrol this
	// device", which needs a one-time code from the operator command.
	ApprovalEnrol = "enrol"
	// ApprovalOtherDevice: this device can never approve here (it runs
	// agents, or it is not enrolled and the caller cannot enrol it): the page
	// points to an enrolled device, or to an admin.
	ApprovalOtherDevice = "other_device"
	// ApprovalPaused: approvals are off for the whole install until an
	// admin resolves something (an unverified machine): no device can
	// approve, and confirming would not help.
	ApprovalPaused = "paused"
)

// Outcomes of a command.status lookup.
const (
	// StatusFound: Ack is the stored outcome of the command, exactly as
	// first returned.
	StatusFound = "found"
	// StatusNone: the hub holds no receipt for that client id from this
	// caller. The command may never have arrived, or its receipt expired:
	// the outcome stays uncertain.
	StatusNone = "none"
	// StatusError: the lookup itself failed. Nothing is known; ask again.
	StatusError = "error"
)

// CommandStatusFrame answers a command.status request. It is a separate
// frame from Ack on purpose: see CmdCommandStatus.
type CommandStatusFrame struct {
	Type     string `json:"type"` // FrameCommandStatus
	ClientID string `json:"clientId"`
	State    string `json:"state"`           // StatusFound | StatusNone | StatusError
	Ack      *Ack   `json:"ack,omitempty"`   // set exactly when State is StatusFound
	Error    string `json:"error,omitempty"` // set when State is StatusError
}

// GoalEdit is a change to a chat's goal (ClientCommand.Goal).
type GoalEdit struct {
	Text      *string `json:"text,omitempty"`
	Done      *string `json:"done,omitempty"`
	BudgetMin *int    `json:"budgetMin,omitempty"`
	State     *string `json:"state,omitempty"`
	Note      *string `json:"note,omitempty"`
	// Summary: what was done and how, with state "met" (or on a met goal).
	Summary *string `json:"summary,omitempty"`
	Clear   bool    `json:"clear,omitempty"`
	// Rev, when given, must be the goal's current revision (Goal.Rev): the
	// change is refused if the goal was replaced meanwhile.
	Rev *int64 `json:"rev,omitempty"`
	// BudgetNoticed records that the over-budget notice of the current
	// revision was given (Papaya's watcher; alone).
	BudgetNoticed bool `json:"budgetNoticed,omitempty"`
}

func (e GoalEdit) validate() error {
	if e.Clear {
		if e.Text != nil || e.Done != nil || e.BudgetMin != nil || e.State != nil || e.Note != nil || e.BudgetNoticed {
			return invalid("a goal is cleared alone (with its revision, rev, at most)")
		}
		return nil
	}
	if e.BudgetNoticed && (e.Text != nil || e.Done != nil || e.BudgetMin != nil || e.State != nil || e.Note != nil || e.Rev == nil) {
		return invalid("budgetNoticed goes alone, with the revision it is about")
	}
	if e.Text == nil && e.Done == nil && e.BudgetMin == nil && e.State == nil && e.Note == nil && e.Summary == nil && !e.BudgetNoticed {
		return invalid("the goal change changes nothing")
	}
	runes := func(s *string) int {
		if s == nil {
			return 0
		}
		return utf8.RuneCountInString(*s)
	}
	switch {
	case e.Text != nil && strings.TrimSpace(*e.Text) == "":
		return invalid("a goal needs words; clear it to remove it")
	case runes(e.Text) > MaxGoalText:
		return invalid("the goal is over %d characters", MaxGoalText)
	case runes(e.Done) > MaxGoalDone:
		return invalid("the done criteria are over %d characters", MaxGoalDone)
	case runes(e.Note) > MaxGoalNote:
		return invalid("the note is over %d characters", MaxGoalNote)
	case runes(e.Summary) > MaxGoalSummary:
		return invalid("the summary is over %d characters", MaxGoalSummary)
	case e.Summary != nil && (e.State == nil || *e.State != GoalMet || e.Rev == nil):
		return invalid("a summary is written when marking the goal met, with the revision you checked (state met, rev)")
	case e.BudgetMin != nil && (*e.BudgetMin < 0 || *e.BudgetMin > MaxGoalMin):
		return invalid("the budget is 0 to %d minutes", MaxGoalMin)
	}
	if e.State != nil {
		switch *e.State {
		case GoalActive, GoalPaused, GoalMet:
		default:
			return invalid("unknown goal state %q", *e.State)
		}
	}
	return nil
}
