package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// ---- chat runs only on machines selected for it ----
// (reviews/switch-tonight.md, blocking 3)

var allHosts = []string{"box.tail0000.ts.net", "bobbox.tail0000.ts.net", "spare.tail0000.ts.net"}

func (f *chatFix) chatMachines(id ident) httpapi.ChatMachinesView {
	f.t.Helper()
	code, body, _ := f.call(id, "GET", "/api/chat/machines", nil, "")
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
	var v httpapi.ChatMachinesView
	require.NoError(f.t, json.Unmarshal(body, &v))
	return v
}

func chatStates(v httpapi.ChatMachinesView) map[string]string {
	out := map[string]string{}
	for _, m := range v.Configured {
		out[m.Name] = m.Chat
	}
	return out
}

// shellChat is each machine's chat value in the shell's machine list.
func (f *chatFix) shellChat(id ident, cookie string) map[string]string {
	f.t.Helper()
	code, body, _ := f.call(id, "GET", "/api/threads", nil, cookie)
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
	var l httpapi.ThreadList
	require.NoError(f.t, json.Unmarshal(body, &l))
	out := map[string]string{}
	for _, m := range l.Machines {
		out[m.Name] = m.Chat
	}
	return out
}

type refusal struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func asRefusal(t *testing.T, body []byte) refusal {
	t.Helper()
	var r refusal
	require.NoErrorf(t, json.Unmarshal(body, &r), "%s", body)
	return r
}

// The single-person pilot's default with exactly one configured machine:
// that machine is allowed with no configuration at all.
func TestChatMachinesDefaultAllowsTheOnlyMachine(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true, chatDefault: true, staticHosts: allHosts[:1]})
	require.NoError(t, f.settings.Update(func(s *setup.Settings) { s.Machines = s.Machines[:1] }))
	phone := f.bootstrap()
	v := f.chatMachines(rootPhone)
	require.False(t, v.Selected)
	require.Equal(t, map[string]string{"box": agent.MachineChatAllowed}, chatStates(v))
	require.Equal(t, map[string]string{"box": agent.MachineChatAllowed}, f.shellChat(rootPhone, phone))
	f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
}

// With several configured machines and nothing selected, the pilot allows
// none: a creation is refused with machine_not_allowed, words naming the
// machine and where to allow it, before any identification or connection,
// with nothing written and nothing claimed. Terminals list every machine;
// the shell marks them not allowed.
func TestChatMachinesDefaultWithSeveralAllowsNone(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true, chatDefault: true, staticHosts: allHosts})
	phone := f.bootstrap()
	v := f.chatMachines(rootPhone)
	require.Equal(t, map[string]string{"box": agent.MachineChatNotAllowed, "bobbox": agent.MachineChatNotAllowed, "spare": agent.MachineChatNotAllowed}, chatStates(v))
	require.Equal(t, map[string]string{"box": agent.MachineChatNotAllowed, "bobbox": agent.MachineChatNotAllowed, "spare": agent.MachineChatNotAllowed}, f.shellChat(rootPhone, phone))

	writes, ids, sent := f.db.writes.Load(), f.ident.callsFor("box.tail0000.ts.net"), f.targets.sentTo("node:nBox")
	p := f.policy()
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/work/project", "agent": agent.KindClaude}, phone)
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	r := asRefusal(t, body)
	require.Equal(t, "machine_not_allowed", r.Code)
	require.Contains(t, r.Error, "chat is not allowed on box")
	require.Contains(t, r.Error, "PUT /api/chat/machines")
	require.Equal(t, writes, f.db.writes.Load(), "something was written")
	require.Equal(t, ids, f.ident.callsFor("box.tail0000.ts.net"), "the machine was identified")
	require.Equal(t, sent, f.targets.sentTo("node:nBox"), "a connection was made")
	require.Equal(t, p, f.policy())
	f.requireNoCreation("box", "nBox")

	// A machine that is not configured at all is never allowed either.
	code, body, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "desk.tail0000.ts.net", "cwd": "/w", "agent": agent.KindClaude}, phone)
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	require.Equal(t, "machine_not_allowed", asRefusal(t, body).Code)
}

// The environment's list is the ceiling: with nothing selected it is the
// list; the route cannot add a machine outside it; a selection inside it
// applies; and a selection saved earlier is capped by it.
func TestChatMachinesEnvironmentCeiling(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true, chatDefault: true, chatCeiling: []string{"box", "BobBox.tail0000.ts.net."}})
	phone := f.bootstrap()
	v := f.chatMachines(rootPhone)
	require.Equal(t, []string{"box", "BobBox.tail0000.ts.net."}, v.Ceiling)
	require.Equal(t, map[string]string{"box": agent.MachineChatAllowed, "bobbox": agent.MachineChatAllowed, "spare": agent.MachineChatNotAllowed}, chatStates(v))

	p := f.policy()
	code, body, _ := f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"box", "spare"}}, phone)
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	r := asRefusal(t, body)
	require.Equal(t, "machine_not_allowed", r.Code)
	require.Contains(t, r.Error, "spare is outside")
	require.Equal(t, p, f.policy(), "a refused change moved the policy")
	require.False(t, f.settings.Get().ChatMachinesChosen)

	code, body, _ = f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"bobbox"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, map[string]string{"box": agent.MachineChatNotAllowed, "bobbox": agent.MachineChatAllowed, "spare": agent.MachineChatNotAllowed}, chatStates(f.chatMachines(rootPhone)))

	// A selection saved before the ceiling was narrowed is capped by it.
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "spare"}))
	require.Equal(t, map[string]string{"box": agent.MachineChatAllowed, "bobbox": agent.MachineChatNotAllowed, "spare": agent.MachineChatNotAllowed}, chatStates(f.chatMachines(rootPhone)))
}

// PUT /api/chat/machines is a policy transition: an admin with an approving
// session on an enrolled device, from the page, every refusal coded; the
// policy version is raised once, the selection saved and audited, names
// resolved to the configured machines.
func TestChatMachinesRoute(t *testing.T) {
	f := newChatFix(t, fixOpts{chatDefault: true})
	phone, aliceSession := f.aliceApprover()
	put := func(id ident, body any, cookie string, origin bool) (int, refusal) {
		code, raw, _ := f.callOrigin(id, "PUT", "/api/chat/machines", body, cookie, origin)
		var r refusal
		_ = json.Unmarshal(raw, &r)
		return code, r
	}
	p := f.policy()
	sel := map[string]any{"machines": []string{"box"}}

	code, r := put(rootPhone, sel, "", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "needs_session", r.Code, "no session")
	code, r = put(alicePhone, sel, aliceSession, true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "forbidden", r.Code, "a member")
	code, r = put(rootPhone, sel, phone, false)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "forbidden", r.Code, "no Origin")
	code, r = put(rootPhone, map[string]any{"machines": []string{"nowhere"}}, phone, true)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "unknown_machine", r.Code)
	code, r = put(rootPhone, map[string]any{"names": []string{"box"}}, phone, true)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "forbidden", r.Code, "a malformed body")
	require.Equal(t, p, f.policy(), "a refusal moved the policy")
	require.False(t, f.settings.Get().ChatMachinesChosen)

	code, raw, _ := f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"Box.tail0000.ts.net", "box", "spare"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", raw)
	var v httpapi.ChatMachinesView
	require.NoError(t, json.Unmarshal(raw, &v))
	require.True(t, v.Selected)
	require.Equal(t, []string{"box", "spare"}, v.Machines, "names resolved to the configured machines, once each")
	require.Equal(t, p+1, f.policy(), "the policy version is raised once")
	entries, err := f.mem.ListAudit(t.Context(), store.AuditFilter{})
	require.NoError(t, err)
	audited := false
	for _, e := range entries {
		audited = audited || (e.Action == "chat.machines" && e.Target == "box,spare" && e.Actor == root)
	}
	require.True(t, audited, "the change is audited")

	// The member reads nothing of it.
	code, _, _ = f.call(alicePhone, "GET", "/api/chat/machines", nil, aliceSession)
	require.Equal(t, http.StatusForbidden, code)

	// An empty selection allows none.
	code, raw, _ = f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", raw)
	for _, st := range chatStates(f.chatMachines(rootPhone)) {
		require.Equal(t, agent.MachineChatNotAllowed, st)
	}
}

// A thread whose machine is taken off the selection can neither write nor
// launch: the dispatch gate refuses both with the reason, as it refuses a
// quarantined machine; allowing it again admits work again.
func TestChatMachinesDelistedThreadCannotDispatchOrLaunch(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	ask := func(launch bool) (bool, string) {
		release, ok, why := f.chat.DispatchGate(context.Background(), threads.DispatchInfo{
			Machine: th.Machine, ThreadID: th.ID, Kind: "init", Launch: launch, Authority: store.AuthorityNone,
		})
		if ok {
			release()
		}
		return ok, why
	}
	for _, launch := range []bool{false, true} {
		ok, why := ask(launch)
		require.Truef(t, ok, "launch %v before: %s", launch, why)
	}

	code, raw, _ := f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"spare"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", raw)
	for _, launch := range []bool{false, true} {
		ok, why := ask(launch)
		require.Falsef(t, ok, "launch %v admitted on a de-listed machine", launch)
		require.Equal(t, httpapi.ReasonMachineNotAllowed, why)
	}
	// A new thread there is refused too.
	code, raw, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": agent.KindClaude}, phone)
	require.Equalf(t, http.StatusForbidden, code, "%s", raw)

	code, raw, _ = f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"box"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", raw)
	ok, why := ask(true)
	require.Truef(t, ok, "allowed again: %s", why)
}
