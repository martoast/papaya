package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
)

// waitChat fails the test if the chat's sockets do not all finish.
func waitChat(t *testing.T, f *chatFix) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		f.chat.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a chat socket left goroutines running")
	}
}

func TestAnotherOwnersIDsAnswerAsMissing(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	ta := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	tb := f.createThread(bobPhone, "", map[string]string{"machine": "bobbox"})
	bobReq := f.dial(bobPhone, dialOpts{}).pendingRequest(tb.ID)

	// Bob's own history, a page of one, gives an item id and a cursor.
	code, body, _ := f.call(bobPhone, "GET", "/api/threads/"+tb.ID+"/history?limit=1", nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var page httpapi.HistoryPage
	require.NoError(t, json.Unmarshal(body, &page))
	require.Len(t, page.Items, 1)
	require.NotEmpty(t, page.NextCursor, "the thread has more than one item")
	itemID, cursor := page.Items[0].ID, page.NextCursor
	code, _, _ = f.call(bobPhone, "GET", "/api/threads/"+tb.ID+"/history?limit=1&cursor="+url.QueryEscape(cursor), nil, "")
	require.Equal(t, http.StatusOK, code, "the owner's own cursor works")

	get := func(id ident, path string) (int, string) {
		code, body, _ := f.call(id, "GET", path, nil, "")
		return code, string(body)
	}
	missingCode, missingBody := get(alicePhone, "/api/threads/t-missing/history")
	require.Equal(t, http.StatusNotFound, missingCode)
	for name, path := range map[string]string{
		"another owner's thread":         "/api/threads/" + tb.ID + "/history",
		"another owner's thread, paged":  "/api/threads/" + tb.ID + "/history?limit=5&cursor=" + url.QueryEscape(cursor),
		"another owner's item":           "/api/items/" + url.PathEscape(itemID),
		"a missing item":                 "/api/items/i-missing",
		"another thread's cursor":        "/api/threads/" + ta.ID + "/history?cursor=" + url.QueryEscape(cursor),
		"a malformed cursor":             "/api/threads/" + ta.ID + "/history?cursor=not-a-cursor",
		"a bad limit on a hidden thread": "/api/threads/" + tb.ID + "/history?limit=x",
	} {
		code, body := get(alicePhone, path)
		require.Equalf(t, missingCode, code, "%s", name)
		require.Equalf(t, missingBody, body, "%s answers exactly as a missing thread", name)
	}

	// An admin sees a teammate's thread and item, but a cursor still belongs
	// to its own thread.
	code, _ = get(rootPhone, "/api/threads/"+tb.ID+"/history")
	require.Equal(t, http.StatusOK, code)
	code, body2 := get(rootPhone, "/api/items/"+url.PathEscape(itemID))
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, body2, itemID)
	code, body3 := get(rootPhone, "/api/threads/"+ta.ID+"/history?cursor="+url.QueryEscape(cursor))
	require.Equal(t, missingCode, code, "a cursor from thread B is refused on thread A")
	require.Equal(t, missingBody, body3)

	// The list shows each their own; the admin sees both.
	var list httpapi.ThreadList
	_, body, _ = f.call(alicePhone, "GET", "/api/threads", nil, "")
	require.NoError(t, json.Unmarshal(body, &list))
	require.Len(t, list.Threads, 1)
	require.Equal(t, ta.ID, list.Threads[0].ID)
	_, body, _ = f.call(rootPhone, "GET", "/api/threads", nil, "")
	require.NoError(t, json.Unmarshal(body, &list))
	require.Len(t, list.Threads, 2)

	// On the socket: subscribing, sending and answering with another
	// owner's ids answer exactly as missing ones.
	w := f.dial(alicePhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": tb.ID})
	hidden := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": "t-missing"})
	missing := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "not_found", hidden.Code)
	require.Equal(t, strings.Replace(string(hidden.raw), tb.ID, "t-missing", 1), string(missing.raw))

	sameAck := func(a, b frame) {
		t.Helper()
		require.False(t, a.OK)
		require.Equal(t, "not_found", a.Code, "%s", a.raw)
		require.Equal(t, a.Code, b.Code)
		require.Equal(t, a.Error, b.Error)
	}
	sameAck(w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": tb.ID, "text": "hi"}),
		w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": "t-missing", "text": "hi"}))
	sameAck(w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": bobReq.ID, "decision": "deny"}),
		w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": "q-missing", "decision": "deny"}))
	// A mixed pair: her own thread with his request.
	sameAck(w.do(map[string]any{"type": agent.CmdRequestRespond, "threadId": ta.ID, "requestId": bobReq.ID, "decision": "deny"}),
		w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": "q-missing", "decision": "deny"}))
	require.Zero(t, countOf(f.outboxKinds(tb.ID), "respond"))
}

func TestTheSocketDecodesStrictlyAndStaysUsable(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.identifiedFirst()
	w := f.dial(rootPhone, dialOpts{})

	w.send(`{"type":"message.send","clientId":"c1","threadId":"t","text":"x","bogus":1}`)
	ack := w.next()
	require.Equal(t, agent.FrameAck, ack.Type)
	require.Equal(t, "c1", ack.ClientID, "the refusal names the command when its clientId can be read")
	require.False(t, ack.OK)
	require.Equal(t, "invalid", ack.Code)

	for _, bad := range []string{`not json`, `{"type":"nope"}`, `{"type":"ping"} {"type":"ping"}`, `{"type":"message.send","threadId":"t","text":"x"}`} {
		w.send(bad)
		ack := w.next()
		require.Equalf(t, "invalid", ack.Code, "%s", bad)
		require.Empty(t, ack.ClientID)
	}

	w.send(map[string]any{"type": agent.CmdPing})
	require.Equal(t, agent.FramePong, w.next().Type, "the socket is still usable")
}

func TestTheSocketNeedsThePage(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	_, resp, err := f.dialRaw(rootPhone, dialOpts{noOrig: true})
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	srv := f.server(rootPhone)
	h := http.Header{"Origin": {"https://elsewhere.example"}}
	_, resp, err = websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/chat", h)
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestSubscribeGivesSnapshotSyncedThenEventsInOrder(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{})

	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	snap := w.next()
	require.Equal(t, agent.FrameThreadSnapshot, snap.Type, "%s", snap.raw)
	synced := w.next()
	require.Equal(t, agent.FrameThreadSynced, synced.Type, "%s", synced.raw)
	require.Equal(t, snap.Seq, synced.Seq)

	w.send(map[string]any{"type": agent.CmdMessageSend, "clientId": "send-1", "threadId": th.ID, "text": "hello"})
	last := synced.Seq
	acked, completed := false, false
	for !acked || !completed {
		fr := w.next()
		switch fr.Type {
		case agent.FrameAck:
			require.True(t, fr.OK, "%s", fr.raw)
			acked = true
		case agent.FrameThreadEvent:
			require.Greaterf(t, fr.Seq, last, "events arrive once each, in order: %s", fr.raw)
			last = fr.Seq
			var ev struct {
				Kind    string `json:"kind"`
				Payload struct {
					Status string `json:"status"`
				} `json:"payload"`
			}
			require.NoError(t, json.Unmarshal(fr.Event, &ev))
			if ev.Kind == agent.EventRun && ev.Payload.Status == string(agent.RunCompleted) {
				completed = true
			}
		case agent.FrameThreadStream:
		default:
			t.Fatalf("unexpected frame %s", fr.raw)
		}
	}

	// Resubscribing from the last seq seen replays only what came after it,
	// then says it is in sync.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID, "afterSeq": last})
	for {
		fr := w.next()
		if fr.Type == agent.FrameThreadSynced {
			require.GreaterOrEqual(t, fr.Seq, last)
			break
		}
		require.NotEqual(t, agent.FrameThreadSnapshot, fr.Type, "a current cursor needs no snapshot")
		if fr.Type == agent.FrameThreadEvent {
			require.Greater(t, fr.Seq, last, "nothing at or before the cursor is replayed")
		}
	}
}

func TestTheSidebarFollowsThreadsItMaySee(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	older := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	f.clock.advance(time.Minute)
	newer := f.createThread(rootPhone, "", map[string]string{"machine": "spare", "sshUser": "ops"})

	rw := f.dial(rootPhone, dialOpts{})
	rw.send(map[string]any{"type": agent.CmdShellSubscribe})
	snap := rw.next()
	require.Equal(t, agent.FrameShellSnapshot, snap.Type)
	require.Len(t, snap.Threads, 2)
	require.Equal(t, []string{newer.ID, older.ID}, []string{snap.Threads[0].ID, snap.Threads[1].ID}, "newest activity first")
	rootTick := <-f.tickers

	aw := f.dial(alicePhone, dialOpts{})
	aw.send(map[string]any{"type": agent.CmdShellSubscribe})
	asnap := aw.next()
	require.Len(t, asnap.Threads, 1, "a teammate sees only her own")
	require.Equal(t, older.ID, asnap.Threads[0].ID)
	aliceTick := <-f.tickers

	// Bob's new thread first, then one of hers.
	bobs := f.createThread(bobPhone, "", map[string]string{"machine": "bobbox"})
	hers := f.createThread(alicePhone, "", map[string]string{"machine": "box"})

	aliceTick <- time.Now()
	fr := aw.next()
	require.Equal(t, agent.FrameShellThread, fr.Type, "%s", fr.raw)
	var row agent.Thread
	require.NoError(t, json.Unmarshal(fr.Thread, &row))
	require.Equal(t, hers.ID, row.ID, "bob's thread never reaches her sidebar")

	rootTick <- time.Now()
	var ids []string
	for range 2 {
		fr := rw.next()
		require.Equal(t, agent.FrameShellThread, fr.Type)
		require.NoError(t, json.Unmarshal(fr.Thread, &row))
		ids = append(ids, row.ID)
	}
	require.Equal(t, []string{bobs.ID, hers.ID}, ids, "an admin sees every thread, in commit order")
}

func TestAtMost32ThreadSubscriptions(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	for i := range 33 {
		f.putThread(agent.Thread{ID: fmt.Sprintf("t-%02d", i), Owner: root, Machine: "box", SSHUser: "dev", Cwd: "/w",
			Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle})
	}
	f.identifiedFirst()
	w := f.dial(rootPhone, dialOpts{})
	for i := range 32 {
		w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": fmt.Sprintf("t-%02d", i)})
	}
	synced := 0
	for synced < 32 {
		if fr := w.next(); fr.Type == agent.FrameThreadSynced {
			synced++
		} else {
			require.Equal(t, agent.FrameThreadSnapshot, fr.Type, "%s", fr.raw)
		}
	}
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": "t-32"})
	fr := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed })
	require.Equal(t, "t-32", fr.ThreadID)
	require.Equal(t, "forbidden", fr.Code, "the limit uses a code of the closed set")
	require.Equal(t, "too many subscriptions on this connection (32)", fr.Error)

	// The limit counts open subscriptions: one fewer makes room.
	w.send(map[string]any{"type": agent.CmdThreadUnsubscribe, "threadId": "t-00"})
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": "t-32"})
	fr = w.until(func(fr frame) bool { return fr.ThreadID == "t-32" })
	require.Equal(t, agent.FrameThreadSnapshot, fr.Type, "%s", fr.raw)
}

func TestClosingTheSocketLeavesNothingRunning(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdShellSubscribe})
	require.Equal(t, agent.FrameShellSnapshot, w.next().Type)
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	require.Equal(t, agent.FrameThreadSnapshot, w.next().Type)
	require.Equal(t, agent.FrameThreadSynced, w.next().Type)

	w.conn.Close()
	// The handler returns only after its read and write pumps, the sidebar
	// poller and every subscription forwarder have returned.
	waitChat(t, f)
}

func TestASlowSocketIsDroppedWithItsSubscriptions(t *testing.T) {
	f := newChatFix(t, fixOpts{queueFrames: 8, queueBytes: 1 << 20})
	title := strings.Repeat("t", 2000)
	for i := range 40 {
		f.putThread(agent.Thread{ID: fmt.Sprintf("t-%02d", i), Owner: root, Title: title, Machine: "box", SSHUser: "dev",
			Cwd: "/w", Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle})
	}
	f.identifiedFirst()
	w := f.dial(rootPhone, dialOpts{rcvBuf: 4096})
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": "t-00"})
	require.Equal(t, agent.FrameThreadSnapshot, w.next().Type)
	require.Equal(t, agent.FrameThreadSynced, w.next().Type)

	// Each shell.subscribe answers with the whole sidebar (about 90 KB). The
	// client keeps asking and reads nothing. Once the network buffers are
	// full the server's writer stalls and its queue fills: it must then drop
	// the socket rather than buffer without limit, and the client's next
	// write fails. Writing blocks only while the server is still reading.
	msg := []byte(`{"type":"shell.subscribe"}`)
	w.conn.SetWriteDeadline(time.Now().Add(60 * time.Second))
	var werr error
	for i := 0; i < 50_000 && werr == nil; i++ {
		werr = w.conn.WriteMessage(websocket.TextMessage, msg)
	}
	require.Error(t, werr, "the server never dropped a client that reads nothing")
	require.NotContains(t, werr.Error(), "timeout", "the server never dropped a client that reads nothing")
	// Its subscriptions and sidebar ended with it.
	waitChat(t, f)
}
