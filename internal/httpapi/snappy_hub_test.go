package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/tsnode"
)

type countingPeers struct {
	mu    sync.Mutex
	calls atomic.Int32
	st    *ipnstate.Status
	err   error
}

func (p *countingPeers) Status(context.Context) (*ipnstate.Status, error) {
	p.calls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	return p.st, nil
}

func (p *countingPeers) setPeers(online map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := &ipnstate.Status{
		Peer:           map[key.NodePublic]*ipnstate.PeerStatus{},
		CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSSuffix: "tail0000.ts.net"},
	}
	for name, on := range online {
		st.Peer[key.NewNode().Public()] = &ipnstate.PeerStatus{
			HostName:     name,
			DNSName:      name + ".tail0000.ts.net.",
			OS:           "linux",
			Online:       on,
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.9")},
		}
	}
	p.st = st
	p.err = nil
}

func (p *countingPeers) setErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

type switchWho struct {
	mu sync.Mutex
	id ident
}

func (w *switchWho) set(id ident) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.id = id
}

func (w *switchWho) WhoIs(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error) {
	w.mu.Lock()
	id := w.id
	w.mu.Unlock()
	return id.WhoIs(ctx, remoteAddr)
}

func TestHostsPeerStatusCacheRespectsScopeAndAllowlist(t *testing.T) {
	dir := t.TempDir()
	settings, err := setup.Open(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{
			{Name: "box", FQDN: "box.tail0000.ts.net", User: "dev"},
			{Name: "spare", FQDN: "spare.tail0000.ts.net", User: "dev"},
		}
	}))
	require.NoError(t, settings.SetTeam([]setup.Member{
		{Login: alice, Machines: []string{"box"}},
	}, func(l string) bool { return l == root }))

	cp := &countingPeers{}
	cp.setPeers(map[string]bool{"box": true, "spare": true})

	var allowSpare atomic.Bool
	allowSpare.Store(true)

	who := &switchWho{id: rootPhone}
	auth := tsnode.NewAuth(who, map[string]bool{root: true}, nil)
	auth.SetMembers(settings.MemberOf)
	api := httpapi.New(nil, auth, cp, nil, httpapi.Options{
		Hostname:           "papaya",
		DefaultSSHUser:     "dev",
		PeerStatusCacheTTL: 150 * time.Millisecond,
		HostAllowed: func(h string) bool {
			if h == "spare" || strings.HasPrefix(h, "spare.") {
				return allowSpare.Load()
			}
			return true
		},
	})
	api.EnableSetup(httpapi.SetupDeps{
		Store: settings,
		Peers: cp,
		Owner: func() string { return root },
	})
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	getHosts := func(as ident) []httpapi.Host {
		who.set(as)
		resp, err := srv.Client().Get(srv.URL + "/api/hosts")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var out []httpapi.Host
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		return out
	}

	// First call populates the peer cache.
	hs := getHosts(rootPhone)
	require.Len(t, hs, 2)
	require.Equal(t, int32(1), cp.calls.Load())

	// Second call within TTL reuses cached peer snapshot.
	hs = getHosts(rootPhone)
	require.Len(t, hs, 2)
	require.Equal(t, int32(1), cp.calls.Load())

	// Policy/allowlist change takes effect immediately even within the TTL.
	allowSpare.Store(false)
	hs = getHosts(rootPhone)
	require.Len(t, hs, 1)
	require.Equal(t, "box", hs[0].Name)
	require.Equal(t, int32(1), cp.calls.Load())

	// Member scope is applied fresh on the SAME cached peer snapshot (never
	// leaked from admin's view) without re-calling Status.
	allowSpare.Store(true)
	ahs := getHosts(alicePhone)
	require.Len(t, ahs, 1)
	require.Equal(t, "box", ahs[0].Name)
	require.Equal(t, int32(1), cp.calls.Load())

	// After TTL expires, fresh peer online state is fetched.
	cp.setPeers(map[string]bool{"box": false, "spare": true})
	time.Sleep(180 * time.Millisecond)
	hs = getHosts(rootPhone)
	require.Equal(t, int32(2), cp.calls.Load())
	byName := map[string]bool{}
	for _, h := range hs {
		byName[h.Name] = h.Online
	}
	require.False(t, byName["box"])
	require.True(t, byName["spare"])

	// Errors are never cached: after TTL expires, a failing Status call does
	// not prevent the next request from recovering immediately.
	cp.setErr(errors.New("tailscaled busy"))
	time.Sleep(180 * time.Millisecond)
	hs = getHosts(rootPhone)
	require.Empty(t, hs)
	callsAfterErr := cp.calls.Load()

	cp.setPeers(map[string]bool{"box": true})
	hs = getHosts(rootPhone)
	require.Len(t, hs, 1)
	require.Equal(t, callsAfterErr+1, cp.calls.Load())
}

func TestShellWakesImmediatelyOnSQLiteCommitDeleteAndPolicy(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	dbDir := filepath.Join(rootDir, "db")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	require.NoError(t, os.Chmod(dbDir, 0o700))
	sqlDB, err := store.OpenSQLiteWithOptions(filepath.Join(dbDir, "papaya.db"), store.SQLiteOptions{
		TrustedRoot: rootDir,
		Attachments: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })

	settings, err := setup.Open(filepath.Join(rootDir, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{
			{Name: "box", FQDN: "box.tail0000.ts.net", User: "dev"},
			{Name: "spare", FQDN: "spare.tail0000.ts.net", User: "dev"},
		}
	}))
	require.NoError(t, settings.SetTeam([]setup.Member{
		{Login: alice, Machines: []string{"box", "spare"}},
	}, func(l string) bool { return l == root }))
	require.NoError(t, settings.SetChatMachines([]string{"box", "spare"}))

	runners := newFakeRunners(echoAgent())
	var chat *httpapi.Chat
	mgr := threads.New(threads.Config{
		Store:      sqlDB,
		Adapters:   map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}},
		Runners:    runners,
		Visible:    func(c agent.Caller, th agent.Thread) bool { return chat.Visible(c, th) },
		CommitGate: func(ctx context.Context) (func(), bool) { return chat.CommitGate(ctx) },
		Deleted:    func(id string) { chat.ThreadRemoved(id) },
	})
	t.Cleanup(func() { mgr.Close() })

	// Production path: NewTicker is nil, so SQLite ChangeNotifier drives wakes
	// with a 5 s fallback tick. Every wake asserted below must arrive well
	// under 1 s, proving the fallback tick was not waited on.
	chat = httpapi.NewChat(httpapi.ChatOptions{
		Store:        sqlDB,
		Manager:      mgr,
		StateDir:     filepath.Join(rootDir, "chat"),
		Accounts:     &fakeAccounts{same: map[string]string{}},
		Targets:      &fakeTargets{key: testHostKey(t), sent: map[string]int{}},
		DeleteThread: ptrBool(true),
	})
	t.Cleanup(func() { chat.Close() })

	makeServer := func(id ident) *httptest.Server {
		auth := tsnode.NewAuth(id, map[string]bool{root: true}, nil)
		auth.SetMembers(settings.MemberOf)
		api := httpapi.New(nil, auth, nil, nil, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev"})
		api.EnableSetup(httpapi.SetupDeps{Store: settings, Owner: func() string { return root }})
		api.EnableChat(chat)
		srv := httptest.NewServer(api.Handler())
		t.Cleanup(srv.Close)
		return srv
	}

	aliceSrv := makeServer(alicePhone)
	rootSrv := makeServer(rootPhone)

	putThread := func(id, machine string) {
		require.NoError(t, sqlDB.CreateThread(ctx, agent.Thread{
			ID: id, Owner: alice, Name: id, Machine: machine, SSHUser: "dev", Cwd: "/w",
			Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle,
		}))
	}
	putThread("th-live-1", "box")
	putThread("th-live-2", "spare")

	wsURL := "ws" + strings.TrimPrefix(aliceSrv.URL, "http") + "/ws/chat"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {aliceSrv.URL}})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	readUntil := func(timeout time.Duration, match func(frame) bool) frame {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for {
			require.NoError(t, conn.SetReadDeadline(deadline))
			_, raw, err := conn.ReadMessage()
			require.NoError(t, err, "timed out waiting for expected shell frame")
			var fr frame
			require.NoError(t, json.Unmarshal(raw, &fr))
			fr.raw = raw
			if match(fr) {
				return fr
			}
		}
	}

	// Read hello, then subscribe to shell.
	readUntil(2*time.Second, func(fr frame) bool { return fr.Type == agent.FrameHello })
	require.NoError(t, conn.WriteJSON(map[string]any{"type": agent.CmdShellSubscribe}))
	snap := readUntil(2*time.Second, func(fr frame) bool { return fr.Type == agent.FrameShellSnapshot })
	require.Len(t, snap.Threads, 2)

	// 1. Committed SQLite update wakes sidebar immediately (< 1 s, not 5 s fallback).
	title := "snappy"
	_, err = sqlDB.CommitBatch(ctx, "th-live-1", store.Batch{
		ThreadPatch: &store.ThreadPatch{Title: &title},
		Events:      []agent.Event{{ThreadID: "th-live-1", Kind: agent.EventThread, Payload: []byte(`{}`)}},
	})
	require.NoError(t, err)
	upd := readUntil(time.Second, func(fr frame) bool {
		return fr.Type == agent.FrameShellThread && strings.Contains(string(fr.Thread), `"snappy"`)
	})
	require.Greater(t, upd.Seq, snap.Seq)

	// 2. Thread deletion wakes sidebar immediately.
	req, err := http.NewRequest(http.MethodDelete, aliceSrv.URL+"/api/threads/th-live-1", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", aliceSrv.URL)
	resp, err := aliceSrv.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	rem := readUntil(time.Second, func(fr frame) bool {
		return fr.Type == agent.FrameShellRemoved && fr.ThreadID == "th-live-1"
	})
	require.Greater(t, rem.Seq, upd.Seq)

	// 3. Policy change removing alice's access to "spare" wakes sidebar immediately.
	body, err := json.Marshal(map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"box"}},
	}})
	require.NoError(t, err)
	preq, err := http.NewRequest(http.MethodPut, rootSrv.URL+"/api/team", strings.NewReader(string(body)))
	require.NoError(t, err)
	preq.Header.Set("Origin", rootSrv.URL)
	preq.Header.Set("Content-Type", "application/json")
	presp, err := rootSrv.Client().Do(preq)
	require.NoError(t, err)
	presp.Body.Close()
	require.Equal(t, http.StatusOK, presp.StatusCode)
	rem2 := readUntil(time.Second, func(fr frame) bool {
		return fr.Type == agent.FrameShellRemoved && fr.ThreadID == "th-live-2"
	})
	require.Greater(t, rem2.Seq, rem.Seq)
}

func ptrBool(v bool) *bool { return &v }

// blockingPeers lets a test synchronize on Status calls (to verify singleflight
// coalescing, bounded timeout, and mid-request policy revocation).
type blockingPeers struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
	st      *ipnstate.Status
}

func (p *blockingPeers) Status(ctx context.Context) (*ipnstate.Status, error) {
	p.calls.Add(1)
	if p.entered != nil {
		select {
		case p.entered <- struct{}{}:
		default:
		}
	}
	select {
	case <-p.release:
		return p.st, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func makePeerStatus(names ...string) *ipnstate.Status {
	st := &ipnstate.Status{
		Peer:           map[key.NodePublic]*ipnstate.PeerStatus{},
		CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSSuffix: "tail0000.ts.net"},
	}
	for _, name := range names {
		st.Peer[key.NewNode().Public()] = &ipnstate.PeerStatus{
			HostName:     name,
			DNSName:      name + ".tail0000.ts.net.",
			OS:           "linux",
			Online:       true,
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.9")},
		}
	}
	return st
}

func TestPeerStatusRefreshCoalescesConcurrentCallers(t *testing.T) {
	bp := &blockingPeers{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		st:      makePeerStatus("box", "spare"),
	}
	auth := tsnode.NewAuth(rootPhone, map[string]bool{root: true}, nil)
	api := httpapi.New(nil, auth, bp, nil, httpapi.Options{
		Hostname:           "papaya",
		DefaultSSHUser:     "dev",
		PeerStatusCacheTTL: time.Second,
	})
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	const N = 8
	var wg sync.WaitGroup
	results := make([][]httpapi.Host, N)
	for i := range N {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := srv.Client().Get(srv.URL + "/api/hosts")
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&results[idx]))
		}(i)
	}

	// Wait until the single flight enters Status, let remaining goroutines queue,
	// then release the single RPC.
	<-bp.entered
	time.Sleep(40 * time.Millisecond)
	close(bp.release)
	wg.Wait()

	require.Equal(t, int32(1), bp.calls.Load(), "concurrent callers on cold/expired cache must coalesce into one Status RPC")
	for i := range N {
		require.Len(t, results[i], 2)
	}
}

func TestShellSubscribeAndListThreadsRevocationRace(t *testing.T) {
	ctx := context.Background()
	rootDir := t.TempDir()
	dbDir := filepath.Join(rootDir, "db")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	require.NoError(t, os.Chmod(dbDir, 0o700))
	sqlDB, err := store.OpenSQLiteWithOptions(filepath.Join(dbDir, "papaya.db"), store.SQLiteOptions{
		TrustedRoot: rootDir,
		Attachments: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })

	settings, err := setup.Open(filepath.Join(rootDir, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{
			{Name: "box", FQDN: "box.tail0000.ts.net", User: "dev"},
			{Name: "spare", FQDN: "spare.tail0000.ts.net", User: "dev"},
		}
	}))
	require.NoError(t, settings.SetTeam([]setup.Member{
		{Login: alice, Machines: []string{"box", "spare"}},
	}, func(l string) bool { return l == root }))
	require.NoError(t, settings.SetChatMachines([]string{"box", "spare"}))

	runners := newFakeRunners(echoAgent())
	var chat *httpapi.Chat
	mgr := threads.New(threads.Config{
		Store:      sqlDB,
		Adapters:   map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}},
		Runners:    runners,
		Visible:    func(c agent.Caller, th agent.Thread) bool { return chat.Visible(c, th) },
		CommitGate: func(ctx context.Context) (func(), bool) { return chat.CommitGate(ctx) },
		Deleted:    func(id string) { chat.ThreadRemoved(id) },
	})
	t.Cleanup(func() { mgr.Close() })

	chat = httpapi.NewChat(httpapi.ChatOptions{
		Store:    sqlDB,
		Manager:  mgr,
		StateDir: filepath.Join(rootDir, "chat"),
		Accounts: &fakeAccounts{same: map[string]string{}},
		Targets:  &fakeTargets{key: testHostKey(t), sent: map[string]int{}},
	})
	t.Cleanup(func() { chat.Close() })

	bp := &blockingPeers{
		entered: make(chan struct{}, 4),
		release: make(chan struct{}),
		st:      makePeerStatus("box", "spare"),
	}
	makeSrv := func(id ident, status httpapi.Statuser) *httptest.Server {
		auth := tsnode.NewAuth(id, map[string]bool{root: true}, nil)
		auth.SetMembers(settings.MemberOf)
		api := httpapi.New(nil, auth, status, nil, httpapi.Options{
			Hostname:       "papaya",
			DefaultSSHUser: "dev",
		})
		api.EnableSetup(httpapi.SetupDeps{Store: settings, Owner: func() string { return root }})
		api.EnableChat(chat)
		srv := httptest.NewServer(api.Handler())
		t.Cleanup(srv.Close)
		return srv
	}
	aliceSrv := makeSrv(alicePhone, bp)
	rootSrv := makeSrv(rootPhone, nil)

	for _, pair := range [][2]string{{"th-box", "box"}, {"th-spare", "spare"}} {
		require.NoError(t, sqlDB.CreateThread(ctx, agent.Thread{
			ID: pair[0], Owner: alice, Name: pair[0], Machine: pair[1], SSHUser: "dev", Cwd: "/w",
			Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle,
		}))
	}

	revokeSpare := func() {
		body, err := json.Marshal(map[string]any{"members": []setup.Member{
			{Login: alice, Machines: []string{"box"}},
		}})
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodPut, rootSrv.URL+"/api/team", strings.NewReader(string(body)))
		require.NoError(t, err)
		req.Header.Set("Origin", rootSrv.URL)
		req.Header.Set("Content-Type", "application/json")
		resp, err := rootSrv.Client().Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}

	// 1. Start GET /api/threads and WS shell.subscribe concurrently while Status
	// is blocked (outside the policy lock!).
	wsURL := "ws" + strings.TrimPrefix(aliceSrv.URL, "http") + "/ws/chat"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {aliceSrv.URL}})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	// Consume initial hello.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err = conn.ReadMessage()
	require.NoError(t, err)

	httpDone := make(chan httpapi.ThreadList, 1)
	go func() {
		resp, err := aliceSrv.Client().Get(aliceSrv.URL + "/api/threads")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var list httpapi.ThreadList
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&list))
		httpDone <- list
	}()
	require.NoError(t, conn.WriteJSON(map[string]any{"type": agent.CmdShellSubscribe}))

	// Wait for both in-flight requests to reach Status (outside the policy gate).
	<-bp.entered
	<-bp.entered

	// Revoke "spare" from alice while both requests are mid-flight. Because
	// Status runs outside chat.gate, PUT /api/team completes immediately!
	revokeSpare()

	// Now unblock Status: neither GET /api/threads nor WS shell.snapshot may
	// leak the revoked "spare" machine or "th-spare" thread.
	close(bp.release)

	httpList := <-httpDone
	require.Len(t, httpList.Threads, 1, "GET /api/threads must not return revoked thread")
	require.Equal(t, "th-box", httpList.Threads[0].ID)
	require.Len(t, httpList.Machines, 1, "GET /api/threads must not return revoked machine")
	require.Equal(t, "box", httpList.Machines[0].Name)

	deadline := time.Now().Add(2 * time.Second)
	var snap frame
	for {
		require.NoError(t, conn.SetReadDeadline(deadline))
		_, raw, err := conn.ReadMessage()
		require.NoError(t, err, "timed out waiting for resynced shell.snapshot")
		var fr frame
		require.NoError(t, json.Unmarshal(raw, &fr))
		if fr.Type == agent.FrameShellSnapshot {
			snap = fr
			break
		}
	}
	require.Len(t, snap.Threads, 1, "WS shell.snapshot must never deliver stale pre-revocation snapshot")
	require.Equal(t, "th-box", snap.Threads[0].ID)
}
