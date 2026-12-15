package httpapi_test

import (
	"context"
	"encoding/json"
	ppeers "github.com/martoast/papaya/internal/peers"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// Team mode (docs/chat/09-teams.md): chat runs with several people. The
// fixture's team: root and ops are admins; alice (machines box and spare)
// and bob (bobbox) are members. Each member sees, steers and deletes only
// their own; an admin sees members' chats (9.1); agents talk only within
// one owner (12 T5).

// person enrols id's own device with a code issued for its login (the
// operator's `papaya chat-enrol-code -login`) and returns a session.
func (f *chatFix) person(id ident) string {
	f.t.Helper()
	code, body := f.enrolWithCode(id, f.enrolmentCode(id.login))
	require.Equalf(f.t, http.StatusOK, code, "enrol %s: %s", id.login, body)
	return f.mint(id)
}

// team is the fixture with root, alice and bob each enrolled and with one
// chat of their own: root on box, alice on spare, bob on bobbox.
type team struct {
	f                   *chatFix
	rootS, aliceS, bobS string
	rootT, aliceT, bobT agent.Thread
	rootW, aliceW, bobW *wsc
}

func newTeam(t *testing.T) *team {
	f := newChatFix(t, fixOpts{})
	tm := &team{f: f}
	tm.rootS = f.bootstrap()
	tm.aliceS = f.person(alicePhone)
	tm.bobS = f.person(bobPhone)
	tm.rootT = f.createThread(rootPhone, tm.rootS, map[string]string{"machine": "box", "name": "rootwork"})
	tm.aliceT = f.createThread(alicePhone, tm.aliceS, map[string]string{"machine": "spare", "name": "alicework"})
	tm.bobT = f.createThread(bobPhone, tm.bobS, map[string]string{"machine": "bobbox", "name": "bobwork"})
	tm.rootW = f.dial(rootPhone, dialOpts{cookie: tm.rootS})
	tm.aliceW = f.dial(alicePhone, dialOpts{cookie: tm.aliceS})
	tm.bobW = f.dial(bobPhone, dialOpts{cookie: tm.bobS})
	return tm
}

func threadIDs(t *testing.T, body []byte) []string {
	t.Helper()
	var out struct {
		Threads []agent.Thread `json:"threads"`
	}
	require.NoErrorf(t, json.Unmarshal(body, &out), "%s", body)
	var ids []string
	for _, th := range out.Threads {
		ids = append(ids, th.ID)
	}
	return ids
}

// A member enrols their own device with a code for their login, and only
// that one; sees and removes only their own devices.
func TestTeamMemberEnrolsOnlyTheirOwnDevice(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.bootstrap()
	aliceCode := f.enrolmentCode(alice)
	code, body, _ := f.call(alicePhone, "PUT", "/api/chat/devices/"+bobPhone.node, map[string]string{"label": "x", "proof": aliceCode}, "")
	require.Equalf(t, http.StatusForbidden, code, "another person's node: %s", body)
	code, _ = f.enrolWithCode(bobPhone, aliceCode)
	require.Equal(t, http.StatusForbidden, code, "alice's code for bob")
	code, out := f.enrolWithCode(alicePhone, aliceCode)
	require.Equalf(t, http.StatusOK, code, "%s", out)
	aliceS := f.mint(alicePhone)

	// With a session, still never another node.
	code, _, _ = f.call(alicePhone, "PUT", "/api/chat/devices/nSomeTablet", map[string]string{"label": "t"}, aliceS)
	require.Equal(t, http.StatusForbidden, code)
	code, _, _ = f.call(alicePhone, "DELETE", "/api/chat/devices/"+rootPhone.node, nil, aliceS)
	require.Equal(t, http.StatusNotFound, code, "the admin's device does not exist for her")
	_, ok := f.settings.Device(rootPhone.node)
	require.True(t, ok)

	code, body, _ = f.call(alicePhone, "GET", "/api/chat/devices", nil, aliceS)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(body), alicePhone.node)
	require.NotContains(t, string(body), rootPhone.node)

	// Her own: relabel and remove.
	code, _, _ = f.call(alicePhone, "PUT", "/api/chat/devices/"+alicePhone.node, map[string]string{"label": "mine"}, aliceS)
	require.Equal(t, http.StatusOK, code)
	code, _, _ = f.call(alicePhone, "DELETE", "/api/chat/devices/"+alicePhone.node, nil, aliceS)
	require.Equal(t, http.StatusNoContent, code)

	// Settings stay the admins'.
	for _, r := range []struct{ method, path string }{{"GET", "/api/chat/machines"}, {"GET", "/api/chat/accounts"}, {"PUT", "/api/team"}} {
		code, _, _ := f.call(alicePhone, r.method, r.path, map[string]any{}, "")
		require.Equalf(t, http.StatusForbidden, code, "%s %s", r.method, r.path)
	}
}

// Members see only their own chats; each other's ids answer as missing on
// every route; the admin sees the members' (9.1), never another admin's.
func TestTeamMembersSeeOnlyTheirOwnChats(t *testing.T) {
	tm := newTeam(t)
	f := tm.f
	for _, c := range []struct {
		who    ident
		cookie string
		own    agent.Thread
		others []agent.Thread
	}{
		{alicePhone, tm.aliceS, tm.aliceT, []agent.Thread{tm.bobT, tm.rootT}},
		{bobPhone, tm.bobS, tm.bobT, []agent.Thread{tm.aliceT, tm.rootT}},
	} {
		code, body, _ := f.call(c.who, "GET", "/api/threads", nil, c.cookie)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{c.own.ID}, threadIDs(t, body), c.who.login)
		for _, o := range c.others {
			for _, r := range []struct{ method, path string }{
				{"GET", "/api/threads/" + o.ID + "/history"},
				{"DELETE", "/api/threads/" + o.ID},
			} {
				code, body, _ := f.call(c.who, r.method, r.path, nil, c.cookie)
				require.Equalf(t, http.StatusNotFound, code, "%s %s %s: %s", c.who.login, r.method, r.path, body)
			}
			st, _ := f.postAttachment(c.who, o.ID, upload{name: "a.png", ctype: "image/png", data: redPNG(t)}, false)
			require.NotEqual(t, http.StatusOK, st, "upload to another's chat")
			require.NotEqual(t, http.StatusCreated, st, "upload to another's chat")
		}
	}
	// The socket: subscribe, send, interrupt, settings, queue: all refused.
	tm.aliceW.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": tm.bobT.ID})
	closed := tm.aliceW.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed && fr.ThreadID == tm.bobT.ID })
	require.Equal(t, "not_found", closed.Code)
	for _, cmd := range []map[string]any{
		{"type": agent.CmdMessageSend, "threadId": tm.bobT.ID, "text": "hi"},
		{"type": agent.CmdRunInterrupt, "threadId": tm.bobT.ID},
		{"type": agent.CmdThreadSet, "threadId": tm.bobT.ID, "name": "mine now"},
		{"type": agent.CmdMessageSend, "threadId": tm.rootT.ID, "text": "hi"},
	} {
		ack := tm.aliceW.do(cmd)
		require.Falsef(t, ack.OK, "%v: %s", cmd, ack.raw)
		require.Equalf(t, "not_found", ack.Code, "%v: %s", cmd, ack.raw)
	}
	got, err := f.mem.GetThread(context.Background(), tm.bobT.ID)
	require.NoError(t, err)
	require.Equal(t, "bobwork", got.Name)

	// The admin: own and both members'.
	code, body, _ := f.call(rootPhone, "GET", "/api/threads", nil, tm.rootS)
	require.Equal(t, http.StatusOK, code)
	require.ElementsMatch(t, []string{tm.rootT.ID, tm.aliceT.ID, tm.bobT.ID}, threadIDs(t, body))
}

// A member starts chats only on their own machines, as the configured
// account, and one machine account belongs to one owner (12 T3).
func TestTeamMemberMachinesAndAccounts(t *testing.T) {
	tm := newTeam(t)
	f := tm.f
	for _, spec := range []map[string]any{
		{"machine": "bobbox", "agent": agent.KindClaude, "cwd": "/w"},                   // bob's machine
		{"machine": "spare", "sshUser": "root", "agent": agent.KindClaude, "cwd": "/w"}, // another account
		{"machine": "box", "agent": agent.KindClaude, "cwd": "/w"},                      // root claimed box's account
	} {
		code, body, _ := f.call(alicePhone, "POST", "/api/threads", spec, tm.aliceS)
		require.NotEqualf(t, http.StatusCreated, code, "%v: %s", spec, body)
	}
}

// Agents talk across the team (Alex, 2026-12-14: "they should all be able to
// message each other ... and know whose agent it is"): a teammate's chats
// are listed, marked as a teammate's with their owner, and can be messaged;
// they are never read, and waited on only for the answer to one's own
// message. Before that, agents talked only within one owner (12 T5).
func TestTeamPeersMessageAcrossTheTeam(t *testing.T) {
	tm := newTeam(t)
	f := tm.f
	second := f.createThread(alicePhone, tm.aliceS, map[string]string{"machine": "spare", "name": "alicetwo", "cwd": "/work/two"})

	list, isErr := f.mcp(tm.aliceT, "list_agents", map[string]any{})
	require.False(t, isErr, list)
	var agents struct {
		Agents []ppeers.Agent `json:"agents"`
	}
	require.NoError(t, json.Unmarshal([]byte(list), &agents), list)
	byName := map[string]ppeers.Agent{}
	for _, a := range agents.Agents {
		byName[a.Name] = a
	}
	require.False(t, byName["alicetwo"].Teammate, "alice's own")
	require.True(t, byName["bobwork"].Teammate && byName["bobwork"].Owner == bob, "bob's, marked: %+v", byName["bobwork"])
	require.True(t, byName["rootwork"].Teammate && byName["rootwork"].Owner == root, "root's, marked: %+v", byName["rootwork"])

	txt, isErr := f.mcp(tm.aliceT, "send_message", map[string]any{"to": "bobwork", "text": "hi bob's agent"})
	require.False(t, isErr, "alice's agent could not message bob's: %s", txt)
	var d ppeers.Delivery
	require.NoError(t, json.Unmarshal([]byte(txt), &d), txt)
	txt, isErr = f.mcp(tm.aliceT, "read_agent", map[string]any{"name": "rootwork"})
	require.True(t, isErr, "alice's agent read root's: %s", txt)
	txt, isErr = f.mcp(tm.aliceT, "wait_for_agent", map[string]any{"name": "bobwork", "timeoutSec": 1})
	require.True(t, isErr, "waited on a teammate's chat with no run of its own: %s", txt)
	txt, isErr = f.mcp(tm.aliceT, "send_message", map[string]any{"to": second.Name, "text": "hi"})
	require.False(t, isErr, txt)

	list, _ = f.mcp(tm.rootT, "list_agents", map[string]any{})
	require.Contains(t, list, "alicework", "an admin's agent lists a member's, as a teammate's")
	txt, isErr = f.mcp(tm.rootT, "send_message", map[string]any{"to": "alicework", "text": "hi"})
	require.False(t, isErr, "root's agent could not message alice's: %s", txt)
}

// Each person has their own Conductor; its overview, ledger and watches are
// its owner's alone; a voice call goes to the caller's own Conductor only.
func TestTeamEachPersonHasTheirOwnConductor(t *testing.T) {
	tm := newTeam(t)
	f := tm.f
	mk := func(id ident, cookie, machine string) agent.Thread {
		code, body, _ := f.call(id, "POST", "/api/threads", map[string]any{"machine": machine, "agent": agent.KindClaude, "cwd": "/work/c", "conductor": true}, cookie)
		require.Equalf(t, http.StatusCreated, code, "%s: %s", id.login, body)
		var th agent.Thread
		require.NoError(t, json.Unmarshal(body, &th))
		return th
	}
	aliceC := mk(alicePhone, tm.aliceS, "spare")
	bobC := mk(bobPhone, tm.bobS, "bobbox")
	rootC := mk(rootPhone, tm.rootS, "box")

	over, _ := f.mcp(aliceC, "overview", map[string]any{})
	require.Contains(t, over, "alicework")
	require.NotContains(t, over, "bobwork")
	require.NotContains(t, over, "rootwork")
	over, _ = f.mcp(rootC, "overview", map[string]any{})
	require.NotContains(t, over, "alicework", "the admin's Conductor runs the admin's own")

	_, isErr := f.mcp(aliceC, "ledger_set", map[string]any{"intents": []string{"alice's plan"}})
	require.False(t, isErr)
	led, _ := f.mcp(bobC, "ledger_get", map[string]any{})
	require.NotContains(t, led, "alice's plan")
	txt, isErr := f.mcp(aliceC, "watch_agent", map[string]any{"name": "bobwork"})
	require.True(t, isErr, "alice watches bob's: %s", txt)
}

// A voice call goes only to the caller's own Conductor; a member may call
// theirs.
func TestTeamVoiceIsTheOwnersOnly(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	rootS := f.bootstrap()
	aliceS := f.person(alicePhone)
	sdp := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\n"
	mk := func(id ident, cookie, machine string) agent.Thread {
		code, body, _ := f.call(id, "POST", "/api/threads", map[string]any{"machine": machine, "agent": agent.KindClaude, "cwd": "/work/c", "conductor": true}, cookie)
		require.Equalf(t, http.StatusCreated, code, "%s: %s", id.login, body)
		var th agent.Thread
		require.NoError(t, json.Unmarshal(body, &th))
		return th
	}
	rootC := mk(rootPhone, rootS, "box")
	aliceC := mk(alicePhone, aliceS, "spare")

	code, body, _ := f.call(alicePhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": rootC.ID, "sdp": sdp}, aliceS)
	require.Equalf(t, http.StatusNotFound, code, "alice calls root's: %s", body)
	code, body, _ = f.call(rootPhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": aliceC.ID, "sdp": sdp}, rootS)
	require.Equalf(t, http.StatusNotFound, code, "root calls alice's: %s", body)
	code, body, _ = f.call(alicePhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": aliceC.ID, "sdp": sdp}, aliceS)
	require.Equalf(t, http.StatusOK, code, "alice calls hers: %s", body)
	var started struct{ CallID string }
	require.NoError(t, json.Unmarshal(body, &started))
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+started.CallID, nil, rootS)
	require.NotEqual(t, http.StatusOK, code, "root ends alice's call")
	require.NotEqual(t, http.StatusNoContent, code, "root ends alice's call")
}

// Removing a member cuts them off at once (9.2): their open socket ends
// without waiting for a frame of theirs, their routes refuse, and their
// agents lose every Papaya tool. The other member is untouched.
func TestTeamRemovingAMemberCutsThemOffAtOnce(t *testing.T) {
	tm := newTeam(t)
	f := tm.f
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, tm.rootS)
	require.Equalf(t, http.StatusOK, code, "%s", body)

	tm.aliceW.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := tm.aliceW.conn.ReadMessage()
		if err != nil {
			require.False(t, strings.Contains(err.Error(), "timeout"), "alice's socket stayed open: %v", err)
			break
		}
		require.NotContains(t, string(data), `"type":"thread`, "a thread frame after removal")
	}
	code, _, _ = f.call(alicePhone, "GET", "/api/threads", nil, tm.aliceS)
	require.Equal(t, http.StatusForbidden, code)
	_, _, err := f.dialRaw(alicePhone, dialOpts{cookie: tm.aliceS})
	require.Error(t, err, "no new socket")
	txt, isErr := f.mcp(tm.aliceT, "list_agents", map[string]any{})
	require.True(t, isErr)
	require.Contains(t, txt, "no longer on the team")

	// Bob is untouched.
	tm.bobW.send(map[string]any{"type": agent.CmdPing})
	tm.bobW.until(func(fr frame) bool { return fr.Type == agent.FramePong })
	list, isErr := f.mcp(tm.bobT, "list_agents", map[string]any{})
	require.False(t, isErr, list)
}
