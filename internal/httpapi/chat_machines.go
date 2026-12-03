package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// Machines chat may run on (docs/chat/reviews/switch-tonight.md, blocking 3).
//
// A configured machine may be logged into with another person's OS account
// (a teammate's machine the owner can open terminals on). A chat thread
// there would run an agent as that person, whoever is on the team. So chat
// runs only on machines the operator selected for it:
//
//   - the environment's PAPAYA_CHAT_MACHINES (ChatOptions.ChatMachines), when
//     set, is a ceiling: nothing outside it is ever allowed;
//   - the admin's selection, saved in the settings file through
//     PUT /api/chat/machines, is the list within that ceiling;
//   - with no selection saved, the ceiling is the list when it is set; with
//     neither, in the single-person pilot, NO machine is allowed (fail
//     closed), except that an install with exactly one configured machine
//     allows that one, so a fresh single-machine try-out works with no
//     configuration. (A hub outside the pilot, which only tests build,
//     allows every configured machine.)
//
// Names are matched as the chat code matches a typed host to a configured
// machine everywhere else (normHost against the machine's name and full
// name), never by a loose comparison, and only configured machines can ever
// be allowed. The rule is read from the settings on every check, so a
// change applies at once. It is enforced at creation (before any connection
// is made) and by the dispatch gate (every write and every launch of an
// existing thread); terminals do not consult it.

// Values of agent.Machine.Chat.
const (
	machineChatAllowed    = agent.MachineChatAllowed
	machineChatNotAllowed = agent.MachineChatNotAllowed
)

// refusalMachineNotAllowed: chat is not allowed on that machine (POST
// /api/threads), or a machine named in PUT /api/chat/machines is outside the
// environment's ceiling.
const refusalMachineNotAllowed = "machine_not_allowed"

// refusalUnknownMachine: PUT /api/chat/machines named a machine that is not
// configured.
const refusalUnknownMachine = "unknown_machine"

// ReasonMachineNotAllowed is the reason recorded on a row (and told to the
// person) when its thread's machine is no longer selected for chat.
const ReasonMachineNotAllowed = "chat is no longer allowed on this machine; an admin can allow it again in the chat machine settings"

// configuredMachine finds the configured machine a host names (by its name
// or its full name, normalised).
func configuredMachine(machines []setup.Machine, host string) (setup.Machine, bool) {
	h := normHost(host)
	if h == "" {
		return setup.Machine{}, false
	}
	for _, m := range machines {
		if h == normHost(m.Name) || (m.FQDN != "" && h == normHost(m.FQDN)) {
			return m, true
		}
	}
	return setup.Machine{}, false
}

// canonicalNames resolves names to configured machine names, dropping the
// ones that name no configured machine.
func canonicalNames(machines []setup.Machine, names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		if m, ok := configuredMachine(machines, n); ok {
			out[m.Name] = true
		}
	}
	return out
}

// chatAllowed is the set of configured machine names chat may run on now.
func (s *Server) chatAllowed() map[string]bool {
	st := s.store()
	if st == nil || s.chat == nil {
		return map[string]bool{}
	}
	set := st.Get()
	ceiling := s.chat.opts.ChatMachines
	var allowed map[string]bool
	switch {
	case set.ChatMachinesChosen:
		allowed = canonicalNames(set.Machines, set.ChatMachines)
	case ceiling != nil:
		allowed = canonicalNames(set.Machines, ceiling)
	case !s.chat.onePerson:
		allowed = map[string]bool{}
		for _, m := range set.Machines {
			allowed[m.Name] = true
		}
	case len(set.Machines) == 1:
		allowed = map[string]bool{set.Machines[0].Name: true}
	default:
		allowed = map[string]bool{}
	}
	if ceiling != nil {
		capped := canonicalNames(set.Machines, ceiling)
		for n := range allowed {
			if !capped[n] {
				delete(allowed, n)
			}
		}
	}
	return allowed
}

// chatAllowedName reports whether host names a configured machine (by its
// name or full name), that machine's name (or the host, normalised), and
// whether chat may run on it. A host that names no configured machine (an
// address, say) is decided on its canonical target instead (canonicalTarget,
// at creation), never by this name.
func (s *Server) chatAllowedName(host string) (name string, configured, allowed bool) {
	st := s.store()
	if st == nil {
		return normHost(host), false, false
	}
	m, ok := configuredMachine(st.Get().Machines, host)
	if !ok {
		return normHost(host), false, false
	}
	return m.Name, true, s.chatAllowed()[m.Name]
}

// chatAllowedRecord reports whether chat may run on the machine of a
// verified identity record (the one a thread's target resolves to,
// targetRecord): the configured machine the record was dialled as must be
// allowed. A record that no configured machine names any more is not.
func (s *Server) chatAllowedRecord(rec setup.MachineID) bool {
	st := s.store()
	if st == nil {
		return false
	}
	allowed := s.chatAllowed()
	for _, m := range st.Get().Machines {
		if rec.Host == preciseName(m.Name, m.FQDN) {
			return allowed[m.Name]
		}
	}
	return false
}

// machineChat is the agent.Machine.Chat value of a host the shell lists.
func (s *Server) machineChat(host string) string {
	if _, _, ok := s.chatAllowedName(host); ok {
		return machineChatAllowed
	}
	return machineChatNotAllowed
}

// errMachineNotAllowed words the refusal of a creation on machine.
func errMachineNotAllowed(machine string) string {
	return fmt.Sprintf("chat is not allowed on %s: only machines selected for chat can run agents. "+
		"An admin can allow it in the chat machine settings (PUT /api/chat/machines)", machine)
}

// ChatMachinesView is GET (and the answer of PUT) /api/chat/machines.
type ChatMachinesView struct {
	// Machines is the saved selection (empty when none was saved).
	Machines []string `json:"machines"`
	// Selected says a selection was saved; without one the default applies.
	Selected bool `json:"selected"`
	// Ceiling is PAPAYA_CHAT_MACHINES when it is set.
	Ceiling []string `json:"ceiling,omitempty"`
	// Configured is every configured machine and whether chat is allowed
	// there now.
	Configured []ChatMachineState `json:"configured"`
}

// ChatMachineState is one configured machine in ChatMachinesView.
type ChatMachineState struct {
	Name string `json:"name"`
	Chat string `json:"chat"` // machineChatAllowed or machineChatNotAllowed
}

func (s *Server) chatMachinesView() ChatMachinesView {
	set := s.store().Get()
	allowed := s.chatAllowed()
	v := ChatMachinesView{Machines: append([]string{}, set.ChatMachines...), Selected: set.ChatMachinesChosen,
		Ceiling: s.chat.opts.ChatMachines, Configured: []ChatMachineState{}}
	for _, m := range set.Machines {
		st := ChatMachineState{Name: m.Name, Chat: machineChatNotAllowed}
		if allowed[m.Name] {
			st.Chat = machineChatAllowed
		}
		v.Configured = append(v.Configured, st)
	}
	return v
}

func (s *Server) getChatMachines(w http.ResponseWriter, r *http.Request) {
	if s.store() == nil {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.chatMachinesView())
}

// putChatMachines saves the selection, as a policy transition: the gate's
// write side, the policy version raised first (an authority decided under
// the old selection is no longer current), then the settings saved. Only a
// person with an approving session on an enrolled device may make it (as
// the team and the machines: 12 T1), from the page (Origin, checked by the
// route). Every refusal is coded.
func (s *Server) putChatMachines(w http.ResponseWriter, r *http.Request) {
	st := s.store()
	f, ok := factsOf(r)
	if st == nil || !ok {
		writeRefusal(w, http.StatusNotFound, refusalForbidden, "setup is not available")
		return
	}
	var req struct {
		Machines *[]string `json:"machines"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Machines == nil {
		writeRefusal(w, http.StatusBadRequest, refusalForbidden, `expected {"machines": [names of configured machines]}`)
		return
	}

	c := s.chat
	// Identified now, outside the gate: nothing dials under it.
	s.identifyFirst(r.Context())
	c.writeGate()
	defer c.gate.Unlock()
	a, err := s.authoriseLocked(r.Context(), f, sessionToken(r))
	if err != nil {
		writeRefusal(w, http.StatusForbidden, refusalForbidden, "forbidden")
		return
	}
	if !a.caller.MayApprove(c.now().UnixMilli()) {
		switch {
		case a.approval == agent.ApprovalPaused:
			writeRefusal(w, http.StatusConflict, refusalPaused, errApprovalsPaused)
		case a.approval == agent.ApprovalOtherDevice && f.node != "":
			writeRefusal(w, http.StatusForbidden, refusalWorker, errWorkerDevice)
		default:
			writeRefusal(w, http.StatusForbidden, refusalNeedsSession, errNeedsPersonDevice)
		}
		return
	}
	machines := st.Get().Machines
	var ceiling map[string]bool
	if c.opts.ChatMachines != nil {
		ceiling = canonicalNames(machines, c.opts.ChatMachines)
	}
	names := []string{}
	for _, n := range *req.Machines {
		m, ok := configuredMachine(machines, n)
		if !ok {
			writeRefusal(w, http.StatusBadRequest, refusalUnknownMachine, fmt.Sprintf("%q is not a configured machine", n))
			return
		}
		if ceiling != nil && !ceiling[m.Name] {
			writeRefusal(w, http.StatusForbidden, refusalMachineNotAllowed,
				fmt.Sprintf("%s is outside the machines this Papaya allows chat on (PAPAYA_CHAT_MACHINES); change that setting on the host to add it", m.Name))
			return
		}
		if !slices.Contains(names, m.Name) {
			names = append(names, m.Name)
		}
	}
	err = c.policyChangeLocked(r.Context(), func(version int64) error {
		if err := st.SetChatMachines(names); err != nil {
			return err
		}
		c.audit(r.Context(), f, "chat.machines", strings.Join(names, ","), version)
		return nil
	})
	switch {
	case errors.Is(err, errPolicyNotRaised):
		writeError(w, http.StatusServiceUnavailable, errPolicyNotRaisedMsg)
		return
	case err != nil:
		log.Printf("chat: saving the chat machines: %v", err)
		writeError(w, http.StatusInternalServerError, "could not save the chat machines")
		return
	}
	log.Printf("chat: %s set the machines chat may run on: %v", f.login, names)
	// A machine added is identified now, outside the gate; one removed
	// stopped mattering with the save (chat_restart.go). Open sockets learn
	// either at once.
	c.kickVerifier()
	c.nudgeAll()
	writeJSON(w, http.StatusOK, s.chatMachinesView())
}
