package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/stretchr/testify/require"
)

type pushLog struct {
	mu   sync.Mutex
	sent []string
}

func (p *pushLog) push(_ context.Context, login, title, body, chatID, tag string) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, login+"|"+title+"|"+chatID+"|"+body)
	return 1, nil
}

func (p *pushLog) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

// A chat waiting on the person past the threshold wakes the person's
// Conductor with a report signed as Papaya's watcher, once per episode; the
// phone is not used while the Conductor takes it.
func TestWatcherWakesTheConductor(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	w.pendingRequest(th.ID)

	httpapi.WatchPass(f.chat) // first look: the wait has just begun
	require.False(t, f.hubWroteWithin(condID, "watcher", 200*time.Millisecond), "reported too early")
	f.clock.advance(6 * time.Minute)
	httpapi.WatchPass(f.chat)
	require.True(t, f.hubWrote(condID, "has waited on you for 6 min"), "the Conductor got the report")
	require.True(t, f.hubWrote(condID, "a report from Papaya's watcher, not from the person"), "signed as the watcher")
	require.Empty(t, p.all(), "the Conductor took it: no phone notification")

	// The same episode is not reported again soon.
	before := countLines(f, condID, "Papaya's watcher found")
	f.clock.advance(10 * time.Minute)
	httpapi.WatchPass(f.chat)
	require.False(t, f.hubWroteWithin(condID, "has waited on you for 16 min", 300*time.Millisecond))
	require.Equal(t, before, countLines(f, condID, "Papaya's watcher found"))
}

// With no Conductor the person's phone hears it directly.
func TestWatcherPushesWithoutAConductor(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	w.pendingRequest(th.ID)
	httpapi.WatchPass(f.chat)
	f.clock.advance(6 * time.Minute)
	httpapi.WatchPass(f.chat)
	got := p.all()
	require.Len(t, got, 1)
	require.True(t, strings.HasPrefix(got[0], root+"|builder has waited on you for 6 min|"+th.ID), got[0])
}

func countLines(f *chatFix, threadID, text string) int {
	n := 0
	for _, l := range f.runners.receivedLines() {
		if strings.Contains(string(l), text) {
			n++
		}
	}
	return n
}

var _ = agent.KindClaude

// The hub's own disk nearly full reaches an admin once per episode.
func TestWatcherWarnsOfALowDisk(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	defer httpapi.SetDiskFree(func(string) (uint64, uint64, error) { return 2 << 30, 145 << 30, nil })()
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	httpapi.WatchPass(f.chat)
	httpapi.WatchPass(f.chat)
	got := p.all()
	require.Len(t, got, 1, "%v", got)
	require.Contains(t, got[0], "The Papaya hub is nearly out of disk space")
}

// A reviewer re-reading (the same git show, grep, sed -n many times, no file
// change) is not repeated work: nothing is reported (the Conductor,
// 2026-12-10: Sol's reviews were flagged).
func TestWatcherLetsReadingRepeat(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "reviewer", "cwd": "/work/r"})
	zero := 0
	running := string(agent.ThreadRunning)
	run := "r-review"
	var items []agent.Item
	for i := 0; i < 9; i++ {
		in := []string{"bash -lc 'git show 63e0513'", "rg -n homeShows web/src", "sed -n 1,80p internal/httpapi/chat_home.go"}[i%3]
		payload, _ := json.Marshal(agent.Command{Input: in, ExitCode: &zero})
		items = append(items, agent.Item{ID: fmt.Sprintf("%s/read%d", th.ID, i), ThreadID: th.ID, RunID: run, Pos: int64(1000 + i),
			Type: agent.ItemCommand, Status: agent.ItemCompleted, Payload: payload})
	}
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{Items: items,
		ThreadPatch: &store.ThreadPatch{Status: &running, ActiveRunID: &run}})
	require.NoError(t, err)
	httpapi.WatchPass(f.chat)
	httpapi.WatchPass(f.chat)
	for _, n := range p.all() {
		require.NotContains(t, n, "keeps re-running", "reading flagged as repeated work")
	}
}

// An agent waiting on another (wait_for_agent again and again while a
// review or CI runs) is waiting, not repeating work: nothing is reported.
func TestWatcherLetsWaitingRepeat(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "waiter", "cwd": "/work/w"})
	running := string(agent.ThreadRunning)
	run := "r-wait"
	var items []agent.Item
	for i := 0; i < 9; i++ {
		payload, _ := json.Marshal(agent.Tool{Name: "mcp__papaya__wait_for_agent", Server: "papaya", Input: json.RawMessage(`{"name":"Sol","timeoutSec":600}`)})
		items = append(items, agent.Item{ID: fmt.Sprintf("%s/wait%d", th.ID, i), ThreadID: th.ID, RunID: run, Pos: int64(1000 + i),
			Type: agent.ItemTool, Status: agent.ItemCompleted, Payload: payload})
	}
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{Items: items,
		ThreadPatch: &store.ThreadPatch{Status: &running, ActiveRunID: &run}})
	require.NoError(t, err)
	httpapi.WatchPass(f.chat)
	httpapi.WatchPass(f.chat)
	for _, n := range p.all() {
		require.NotContains(t, n, "keeps re-running", "waiting flagged as repeated work")
	}
}

// A working chat that re-runs the same command with no file change in
// between is reported once; a file change makes a new run legitimate.
func TestWatcherCatchesRepeatedWork(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "colibri", "cwd": "/work/colibri"})
	zero := 0
	running := string(agent.ThreadRunning)
	run := "r-busy"
	var items []agent.Item
	for i := 0; i < 4; i++ {
		payload, _ := json.Marshal(agent.Command{Input: "TOKEN=s3cret node run.mjs --task 89", Description: "Run task 89 with key s3cret-desc", ExitCode: &zero})
		items = append(items, agent.Item{ID: fmt.Sprintf("%s/cmd%d", th.ID, i), ThreadID: th.ID, RunID: run, Pos: int64(1000 + i),
			Type: agent.ItemCommand, Status: agent.ItemCompleted, Payload: payload})
	}
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{Items: items,
		ThreadPatch: &store.ThreadPatch{Status: &running, ActiveRunID: &run}})
	require.NoError(t, err)
	httpapi.WatchPass(f.chat)
	httpapi.WatchPass(f.chat)
	got := p.all()
	require.Len(t, got, 1, "%v", got)
	require.Contains(t, got[0], "colibri keeps re-running the same thing")
	require.NotContains(t, got[0], "s3cret", "a raw command or its description reached a notification")
	// Another step taking the lead, with no new file change: still once.
	var more []agent.Item
	for i := 0; i < 6; i++ {
		payload, _ := json.Marshal(agent.Command{Input: "node run.mjs --task 90", ExitCode: &zero})
		more = append(more, agent.Item{ID: fmt.Sprintf("%s/cmdb%d", th.ID, i), ThreadID: th.ID, RunID: run, Pos: int64(2000 + i),
			Type: agent.ItemCommand, Status: agent.ItemCompleted, Payload: payload})
	}
	_, err = f.mem.CommitBatch(context.Background(), th.ID, store.Batch{Items: more})
	require.NoError(t, err)
	f.clock.advance(6 * time.Minute)
	httpapi.WatchPass(f.chat)
	require.Len(t, p.all(), 1, "%v", p.all())
}
