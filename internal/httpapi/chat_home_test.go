package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
)

// ---- an empty folder means the account's home ----

// A thread created with no folder opens in the account's home folder, as the
// machine reports it over the checked connection; the stored thread and the
// answer carry that absolute path. A folder given keeps its own, and the
// home is not looked up.
func TestEmptyCwdIsTheAccountsHome(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	for _, body := range []map[string]string{
		{"machine": "box", "agent": "claude", "cwd": ""},
		{"machine": "box", "agent": "claude", "name": "second"},
	} {
		code, out, _ := f.call(rootPhone, "POST", "/api/threads", body, "")
		require.Equalf(t, http.StatusCreated, code, "create: %s", out)
		var th agent.Thread
		require.NoError(t, json.Unmarshal(out, &th))
		require.Equal(t, "/home/dev", th.Cwd, "the answer")
		stored, err := f.mem.GetThread(t.Context(), th.ID)
		require.NoError(t, err)
		require.Equal(t, "/home/dev", stored.Cwd, "the stored thread")
	}
	f.accounts.mu.Lock()
	asked := f.accounts.homeAsked
	f.accounts.mu.Unlock()
	require.Equal(t, 2, asked)

	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "cwd": "/srv/project", "name": "third"})
	require.Equal(t, "/srv/project", th.Cwd)
	f.accounts.mu.Lock()
	defer f.accounts.mu.Unlock()
	require.Equal(t, 2, f.accounts.homeAsked, "the home was looked up for a thread that has a folder")
}

// A relative folder is refused before anything is resolved or written.
func TestRelativeCwdIsRefused(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	code, out, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": "claude", "cwd": "work/project"}, "")
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, string(out), "cwd must be an absolute path")
	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Empty(t, ts)
}

// A home folder that cannot be found, or is not absolute, refuses the
// creation naming the machine: no thread, no claim.
func TestUnresolvableHomeRefusesWithNothingWritten(t *testing.T) {
	for name, home := range map[string]func(*httpapi.TargetConn) (string, error){
		"lookup failed": func(*httpapi.TargetConn) (string, error) { return "", errors.New("sh: cd: HOME not set") },
		"not absolute":  func(*httpapi.TargetConn) (string, error) { return "home/dev", nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatFix(t, fixOpts{})
			f.accounts.mu.Lock()
			f.accounts.home = home
			f.accounts.mu.Unlock()
			code, out, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": "claude"}, "")
			require.Equal(t, http.StatusServiceUnavailable, code)
			require.Contains(t, string(out), "cannot find the home folder of dev on box.tail0000.ts.net")
			ts, err := f.mem.ListThreads(t.Context(), storeAll)
			require.NoError(t, err)
			require.Empty(t, ts, "no thread")
			for _, machine := range []string{"box", "node:nBox"} {
				for _, acct := range []string{"dev", "uid-dev"} {
					_, claimed, err := f.mem.ClaimMachineAccount(t.Context(), machine, acct, "probe@example.com")
					require.NoError(t, err)
					require.Truef(t, claimed, "a claim on %s/%s was left behind", machine, acct)
				}
			}
		})
	}
}

type barrierPreparer struct {
	mu     sync.Mutex
	asked  []string
	onCall func()
	retErr error
}

func (p *barrierPreparer) PrepareTarget(_ context.Context, conn *httpapi.TargetConn, _ string) error {
	if p.onCall != nil {
		p.onCall()
	}
	p.mu.Lock()
	p.asked = append(p.asked, conn.Target+"/"+conn.User)
	p.mu.Unlock()
	return p.retErr
}

// POST /api/threads runs EffectiveUser, HomeDir, and PrepareTarget concurrently
// on the single verified connection (a serial implementation would deadlock at
// the barrier) and preserves error precedence (uid -> home -> prepare).
func TestResolveAccountRunsChecksConcurrentlyAndPreservesErrorPrecedence(t *testing.T) {
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	waitAtBarrier := func() {
		started <- struct{}{}
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	prep := &barrierPreparer{onCall: waitAtBarrier}
	f := newChatFix(t, fixOpts{prepare: prep})
	f.accounts.mu.Lock()
	f.accounts.hold = waitAtBarrier
	f.accounts.home = func(conn *httpapi.TargetConn) (string, error) {
		waitAtBarrier()
		return "/home/" + conn.User, nil
	}
	f.accounts.mu.Unlock()

	done := make(chan int, 1)
	go func() {
		code, _, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": "claude"}, "")
		done <- code
	}()

	// All three checks must enter concurrently before any of them is released.
	for i := 0; i < 3; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatalf("expected EffectiveUser, HomeDir, and PrepareTarget to run concurrently (only %d/3 entered)", i)
		}
	}
	close(release)
	require.Equal(t, http.StatusCreated, <-done)
	require.Equal(t, []string{"node:nBox/dev"}, prep.asked)

	// Error precedence: home failure wins over prepare failure when both fail.
	prepErr := &barrierPreparer{retErr: errors.New("runner missing")}
	f2 := newChatFix(t, fixOpts{prepare: prepErr})
	f2.accounts.mu.Lock()
	f2.accounts.home = func(*httpapi.TargetConn) (string, error) { return "", errors.New("HOME unset") }
	f2.accounts.mu.Unlock()
	code, out, _ := f2.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": "claude"}, "")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, string(out), "cannot find the home folder of dev on box.tail0000.ts.net")
}
