package httpapi

import "net/http"

// Machine-readable refusals of the enrolment and session routes
// (PUT and DELETE /api/chat/devices/{nodeId}, GET /api/chat/devices,
// POST and DELETE /api/chat/session). Every 4xx answer of those routes is
// {"error": "<words for a person>", "code": "<one of these>"}; the page
// decides on the code, never on the words.
const (
	// refusalBadCode: the enrolment code is wrong, already used or expired.
	// The three are not told apart.
	refusalBadCode = "bad_code"
	// refusalNeedsSession: this needs an approving session on an enrolled
	// device (or, to enrol this very device, an enrolment code).
	refusalNeedsSession = "needs_session"
	// refusalWorker: this device runs agents; it can never be enrolled or
	// approve.
	refusalWorker = "worker"
	// refusalNotSelf: an enrolment code enrols only the caller's own node,
	// and the node id in the path is another.
	refusalNotSelf = "not_self"
	// refusalPaused: approvals are paused install-wide (a machine is not
	// verified, or the fail-closed latch holds).
	refusalPaused = "paused"
	// refusalNotEnrolled: a session was asked for on a device that is not
	// enrolled.
	refusalNotEnrolled = "not_enrolled"
	// refusalTooManySessions: this login already holds the most live sessions
	// it may. Trying again will not help until one ends, so the page says to
	// end a session on another device first.
	refusalTooManySessions = "too_many_sessions"
	// refusalMachineNotReady: a thread creation refused because chat work
	// cannot run on the machine yet (POST /api/threads; ChatOptions.Prepare):
	// papaya-runner cannot be installed there, or the agent cannot be found
	// there. The words say what to fix on which machine.
	refusalMachineNotReady = "machine_not_ready"
	// refusalLinkedTerminalOff: a terminal for a chat (POST /api/sessions
	// {thread}) is off in this release (pilotLinkedTerminal). Ordinary
	// terminals are not affected.
	refusalLinkedTerminalOff = "linked_terminal_off"
	// refusalDeleteOff: deleting a chat (DELETE /api/threads/{id}) is
	// switched off on this hub (pilotDeleteThread, PAPAYA_CHAT_DELETE).
	refusalDeleteOff = "delete_off"
	// refusalAccountNotAllowed: a thread creation named an SSH account other
	// than the one configured for the machine (POST /api/threads, the
	// single-person pilot: Server.pilotAccount). The words name the machine.
	refusalAccountNotAllowed = "account_not_allowed"
	// refusalForbidden: anything else (not an admin, not on the team, no
	// page Origin, a malformed request, no such device).
	refusalForbidden = "forbidden"
)

// writeRefusal answers a refusal of the enrolment and session routes.
func writeRefusal(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// chatAdminOnly is adminOnly for the enrolment routes: a member gets 403
// with code forbidden.
func (s *Server) chatAdminOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if f, ok := factsOf(r); !ok || f.member {
			writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
			return
		}
		h(w, r)
	}
}

// chatBrowserOnly is browserOnly for the enrolment and session routes.
func (s *Server) chatBrowserOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.browserOrigin(r) {
			writeRefusal(w, http.StatusForbidden, refusalForbidden, "this needs the Papaya page")
			return
		}
		h(w, r)
	}
}
