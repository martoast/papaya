package httpapi

import (
	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/threads"
)

// What the chat pilot offers, and the one place each part is switched.
//
// The browser hides or disables what the hub does not support from the
// hello frame below, never from its own guesses, and the hub refuses the
// same commands itself, so the page and the hub cannot disagree silently: a
// page that offers something the hub refuses gets an invalid ack, not a
// queued message it did not mean to send.

// The pilot switches. Each one is false because the hub or the thread
// manager cannot yet carry the feature through, not because the agent
// lacks it.
const (
	// pilotPlanMode: the thread manager cannot yet handle an agent leaving
	// plan mode (the approved plan-exit transition is not built), so no
	// thread may enter it, on creation or by thread.set.
	pilotPlanMode = false
	// pilotSteer: the pilot leaves steering out (docs/chat/12, Part 1, the
	// accepted "should" findings); a send in steer mode is refused rather
	// than turned into a queued message the person did not ask for.
	pilotSteer = false
)

// pilotModels are the model aliases the picker may offer. The model catalog
// (docs/chat/11) replaces this fixed list.
var pilotModels = []string{"default", "opus", "sonnet", "haiku"}

// frameHello is the type of the frame the hub sends first on every /ws/chat
// connection. It is not yet in internal/agent/wire.go.
const frameHello = "hello"

// HelloFrame is the first frame of every /ws/chat connection, sent before
// anything else, and sent again whenever its content changes on an open
// socket (today only ApproveHere can). The browser offers only what it says.
type HelloFrame struct {
	Type         string           `json:"type"` // "hello"
	Capabilities ChatCapabilities `json:"capabilities"`
}

// ChatCapabilities says what the hub supports for this caller on this
// connection. Every field comes from the hub's real state: a feature the hub
// would refuse is false here.
type ChatCapabilities struct {
	// CommandStatus: command.status answers with a command's stored ack.
	CommandStatus bool `json:"commandStatus"`
	// PlanMode: a thread may be created in, or switched to, plan mode.
	PlanMode bool `json:"planMode"`
	// Steer: message.send may use mode "steer".
	Steer bool `json:"steer"`
	// QueueEdit: queue.edit is carried out.
	QueueEdit bool `json:"queueEdit"`
	// Attachments: message.send may carry attachments.
	Attachments bool `json:"attachments"`
	// ApproveHere: this caller, on this connection, may answer approvals
	// now (agent.Caller.MayApprove). It changes with sessions, devices and
	// machines; the hub sends a new hello when it does.
	ApproveHere bool `json:"approveHere"`
	// Models are the model aliases the picker may offer.
	Models []string `json:"models"`
}

// chatCapabilities is what the hub supports, with approveHere for the caller
// it is sent to.
func chatCapabilities(approveHere bool) ChatCapabilities {
	// Claude is the only agent a thread can be created for (createThread).
	caps := claude.Adapter{}.Capabilities()
	return ChatCapabilities{
		CommandStatus: true,
		PlanMode:      planModeAvailable(),
		Steer:         caps.Steer && pilotSteer,
		// The thread manager refuses queue.edit (threads.Manager.Do).
		QueueEdit: false,
		// No upload route exists, and the manager refuses attachments.
		Attachments: false,
		ApproveHere: approveHere,
		Models:      append([]string(nil), pilotModels...),
	}
}

// planModeAvailable is the one check every entry point that could put a
// thread in plan mode asks.
func planModeAvailable() bool {
	return pilotPlanMode && claude.Adapter{}.Capabilities().Plans
}

// Refusals of what the capabilities say is unavailable.
const (
	errPlanModeUnavailable    = "plan mode is not available yet"
	errSteerUnavailable       = "steering is not available yet; send the message to queue it behind the current run"
	errQueueEditUnavailable   = "queue editing is not available yet"
	errAttachmentsUnavailable = "attachments are not available yet"
)

// unavailable returns the refusal of a command that uses something the
// capabilities say the hub does not support, or nil. It is decided from the
// command alone, before any thread is looked up or the manager is called,
// so it reveals nothing and writes nothing (and so leaves no receipt).
func unavailable(cmd agent.ClientCommand) *agent.Ack {
	caps := chatCapabilities(false)
	msg := ""
	switch {
	case cmd.Type == agent.CmdThreadSet && cmd.PermMode != nil && *cmd.PermMode == agent.ModePlan && !caps.PlanMode:
		msg = errPlanModeUnavailable
	case cmd.Type == agent.CmdMessageSend && cmd.Mode == agent.SendSteer && !caps.Steer:
		msg = errSteerUnavailable
	case cmd.Type == agent.CmdMessageSend && len(cmd.Attachments) > 0 && !caps.Attachments:
		msg = errAttachmentsUnavailable
	case cmd.Type == agent.CmdQueueEdit && !caps.QueueEdit:
		msg = errQueueEditUnavailable
	default:
		return nil
	}
	return &agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: threads.CodeInvalid, Error: msg}
}
