package httpapi

import (
	"net/http"
	"strings"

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
	// pilotOnePerson: chat runs only as the single-person pilot (12 T3,
	// and the reviewer's scope ruling for B7): exactly one authorised human
	// principal across the admin and member lists. The account boundary of
	// T3 for several people (shared terminal accounts, new terminal access
	// to a claimed account, reassignment) is not built, so with more than
	// one person chat is off: its routes answer errChatOff, open sockets
	// end, and saving a team that adds a person is refused while chat is
	// enabled. Terminals are not affected. The deployment selects the pilot
	// explicitly (PAPAYA_CHAT_PILOT=single-person; cmd/papaya), and this
	// switch is the one place the rule is enforced.
	pilotOnePerson = true
	// pilotLinkedTerminal: a terminal opened for a chat (POST /api/sessions
	// with {thread}) is off in this release. QA keeps it out of the main
	// instance until two findings are fixed (reviews/
	// chat-infra-termcwd-5ccd769.md: the first open must check the thread's
	// original account binding; a PTY in use must be fenced on
	// revocation). While it is off the route refuses {thread} with 403
	// linked_terminal_off before anything else, and the hello says so
	// (agent.Capabilities.LinkedTerminal). Ordinary terminals are not
	// affected. ChatOptions.LinkedTerminal (PAPAYA_CHAT_LINKED_TERMINAL=1)
	// turns it on for testing only: not for production until accepted.
	pilotLinkedTerminal = false
	// pilotDeleteThread: deleting a chat (DELETE /api/threads/{id}). While
	// it is off the route refuses every new request with 403 delete_off
	// before anything else, changing nothing, and the hello says so
	// (agent.Capabilities.DeleteThread) so the page hides Delete. A
	// deletion already under way (a thread marked deleting before) still
	// completes or stays pending as designed: the switch gates new requests
	// only, and the operator's `papaya chat-thread forget` still works.
	// ChatOptions.DeleteThread (PAPAYA_CHAT_DELETE=1 or 0) overrides it
	// either way. On: the reviewer's blocking finding on deletion
	// (reviews/release-0.4b-5a7aa16.md, a missing runner executable taken
	// as proof that its agent stopped) is closed in threads/delete.go and
	// cmd/papaya-runner remove; PAPAYA_CHAT_DELETE=0 is the fallback.
	pilotDeleteThread = true
)

// Refusals of the single-person pilot.
const (
	errPilotChatOff = "chat is off: it runs only as the single-person pilot, and this Papaya has more than one " +
		"authorised person (admins and team members). Terminals are not affected."
	errPilotSecondPerson = "chat runs as the single-person pilot, so no second person can be added while it is enabled"
)

// chatOff is why chat is off now, or "" when it is on. In the single-person
// pilot it is read on every check, so a team that reaches the settings by any
// path (a reload, an edit) switches chat off at once.
func (s *Server) chatOff() string {
	if s.chat == nil || !s.chat.onePerson {
		return ""
	}
	people := 0
	if s.auth != nil {
		for _, p := range s.auth.Principals() {
			if strings.HasPrefix(p, "tag:") {
				// A tag is machines, not a person: who uses them is unknown.
				return errPilotChatOff
			}
			people++
		}
	}
	if st := s.store(); st != nil {
		people += st.TeamSize()
	}
	if people != 1 {
		return errPilotChatOff
	}
	return ""
}

// chatOn admits a chat route only while chat is on.
func (s *Server) chatOn(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if msg := s.chatOff(); msg != "" {
			writeError(w, http.StatusServiceUnavailable, msg)
			return
		}
		h(w, r)
	}
}

// pilotModels are the model aliases the picker may offer. The model catalog
// (docs/chat/11) replaces this fixed list.
var pilotModels = []string{"default", "opus", "sonnet", "haiku"}

// The hello frame and its capabilities are part of the wire contract
// (agent.HelloFrame, agent.Capabilities); the aliases keep this package's
// names short.
const frameHello = agent.FrameHello

// HelloFrame is the first frame of every /ws/chat connection.
type HelloFrame = agent.HelloFrame

// ChatCapabilities says what the hub supports for a caller on a connection.
type ChatCapabilities = agent.Capabilities

// chatCapabilities is what the hub supports, with the approval state
// (agent.Approval*) of the caller it is sent to, the pilot switches for the
// linked terminal and deletion, and whether attachments are on for this hub
// (Chat.attachmentsOn). ApproveHere is true exactly when it is
// agent.ApprovalHere.
func chatCapabilities(approval string, linkedTerminal, deleteThread, attachments bool) ChatCapabilities {
	// Claude is the only agent a thread can be created for (createThread).
	caps := claude.Adapter{}.Capabilities()
	c := ChatCapabilities{
		CommandStatus: true,
		PlanMode:      planModeAvailable(),
		Steer:         caps.Steer && pilotSteer,
		// A queued message can be removed or reworded (threads
		// decideQueueEdit); moving one is refused there.
		QueueEdit:   true,
		Attachments: attachments,
		ApproveHere: approval == agent.ApprovalHere,
		Approval:    approval,
		Models:      append([]string(nil), pilotModels...),
		// A terminal for a chat: the pilot switch, or its test override.
		LinkedTerminal: linkedTerminal,
		// Deleting a chat: the pilot switch, or its override.
		DeleteThread: deleteThread,
	}
	if attachments {
		c.Limits = attachmentLimits()
	}
	return c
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
func unavailable(cmd agent.ClientCommand, attachments bool) *agent.Ack {
	caps := chatCapabilities(agent.ApprovalPaused, false, false, attachments)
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
