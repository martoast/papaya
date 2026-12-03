package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/config"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/tsnode"
)

type adminWho struct{}

func (adminWho) WhoIs(context.Context, string) (*apitype.WhoIsResponse, error) {
	return &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nPhone", Name: "phone.tail0000.ts.net."},
		UserProfile: &tailcfg.UserProfile{LoginName: "admin@example.com"},
	}, nil
}

func chatServer(t *testing.T, cfg *config.Config) (*httptest.Server, func()) {
	t.Helper()
	api := httpapi.New(nil, tsnode.NewAuth(adminWho{}, map[string]bool{"admin@example.com": true}, nil), nil,
		fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}, httpapi.Options{Hostname: "papaya"})
	chat, closeChat, err := enableChat(context.Background(), cfg, api, nil, "", nil)
	require.NoError(t, err)
	if !cfg.Chat {
		require.Nil(t, chat, "with chat off there is no chat, no runner client and no manager")
	} else {
		require.NotNil(t, chat.Runner, "with chat on the runner client is built")
	}
	srv := httptest.NewServer(api.Handler())
	return srv, func() { srv.Close(); closeChat() }
}

func TestWithoutTheSwitchChatDoesNotExist(t *testing.T) {
	state := t.TempDir()
	srv, done := chatServer(t, &config.Config{StateDir: state})
	defer done()

	for _, r := range []struct{ method, path string }{
		{"GET", "/api/threads"},
		{"POST", "/api/threads"},
		{"GET", "/api/threads/t1/history"},
		{"GET", "/api/items/i1"},
		{"GET", "/api/chat/devices"},
		{"PUT", "/api/chat/devices/nPhone"},
		{"POST", "/api/chat/session"},
		{"GET", "/ws/chat"},
	} {
		req, err := http.NewRequest(r.method, srv.URL+r.path, nil)
		require.NoError(t, err)
		req.Header.Set("Origin", srv.URL)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equalf(t, http.StatusNotFound, resp.StatusCode, "%s %s", r.method, r.path)
	}
	entries, err := os.ReadDir(state)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing of chat may be created on disk")
}

func TestWithTheSwitchTheStoreLivesInTheStateDir(t *testing.T) {
	state := t.TempDir()
	srv, done := chatServer(t, &config.Config{StateDir: state, Chat: true, ChatPilot: config.ChatPilotSinglePerson})
	defer done()

	resp, err := srv.Client().Get(srv.URL + "/api/threads")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	info, err := os.Stat(filepath.Join(state, "chat"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "the chat directory is private")
	_, err = os.Stat(filepath.Join(state, "chat", "papaya.db"))
	require.NoError(t, err)
}

// The operator command issues a code bound to the recorded owner (or the
// login given), audits it, and the code then works exactly once; the
// server never prints one.
func TestTheOperatorCommandIssuesAnAuditedSingleUseCode(t *testing.T) {
	state := t.TempDir()
	now := time.UnixMilli(1_800_000_000_000)
	_, _, err := issueEnrolCode(state, "", time.Minute, now)
	require.Error(t, err, "no owner recorded and none given")

	settings, err := setup.Open(filepath.Join(state, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.SetBootstrapOwner("admin@example.com"))
	code, who, err := issueEnrolCode(state, "", time.Minute, now)
	require.NoError(t, err)
	require.Equal(t, "admin@example.com", who)

	st, err := store.OpenSQLiteWithOptions(filepath.Join(state, "chat", "papaya.db"), store.SQLiteOptions{TrustedRoot: state})
	require.NoError(t, err)
	audit, err := st.ListAudit(context.Background(), store.AuditFilter{})
	require.NoError(t, err)
	require.NoError(t, st.Close())
	require.Len(t, audit, 1)
	require.Equal(t, "device.enrol.code.issue", audit[0].Action)
	require.Equal(t, "admin@example.com", audit[0].Target)
	require.NotContains(t, fmt.Sprint(audit[0]), code, "the code is not in the audit trail")

	path := settings.ProofPath()
	require.ErrorIs(t, setup.ConsumeProof(path, code, "someone@example.com", now), setup.ErrBadProof)
	require.NoError(t, setup.ConsumeProof(path, code, "admin@example.com", now))
	require.ErrorIs(t, setup.ConsumeProof(path, code, "admin@example.com", now), setup.ErrNoProof)

	// An explicit login, for a tagged node.
	_, who, err = issueEnrolCode(state, "other@example.com", time.Minute, now)
	require.NoError(t, err)
	require.Equal(t, "other@example.com", who)
}

// `papaya chat-machine` queues one request per machine where the hub reads
// them (its chat state directory), mode 600, and refuses what is not a
// machine name; the hub's side is tested in internal/httpapi
// (TestAMachineUnreachableAtStartKeepsApprovalsPaused).
func TestTheOperatorCommandQueuesMachineRequests(t *testing.T) {
	state := t.TempDir()
	now := time.UnixMilli(1_800_000_000_000)
	var out, errOut strings.Builder
	require.Equal(t, 0, queueMachineRequests(state, httpapi.OperatorRemove, []string{"spare", "Box."}, now, &out, &errOut), errOut.String())
	require.Contains(t, out.String(), "remove spare")

	dir := filepath.Join(state, "chat", "operator")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	var got []string
	for _, e := range entries {
		fi, err := e.Info()
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		var req struct{ Action, Machine string }
		require.NoError(t, json.Unmarshal(raw, &req))
		require.Equal(t, httpapi.OperatorRemove, req.Action)
		got = append(got, req.Machine)
	}
	require.ElementsMatch(t, []string{"spare", "box"}, got)

	errOut.Reset()
	require.Equal(t, 1, queueMachineRequests(state, httpapi.OperatorAccept, []string{"a b"}, now, &out, &errOut))
	require.Contains(t, errOut.String(), "not a machine name")
	require.Equal(t, 2, machineCommand([]string{"forget", "spare"}, &out, &errOut), "an unknown action")
}

// `papaya chat-thread forget` records the operator's request in the audit
// trail, for a thread whose deletion was asked for only; the hub's side is
// tested in internal/threads (TestDeleteForgottenByTheOperator).
func TestTheOperatorCommandForgetsADeletionsRunner(t *testing.T) {
	state := t.TempDir()
	now := time.UnixMilli(1_800_000_000_000)
	ctx := context.Background()
	st, err := store.OpenSQLiteWithOptions(filepath.Join(state, "chat", "papaya.db"), store.SQLiteOptions{TrustedRoot: state})
	require.NoError(t, err)
	for _, id := range []string{"t-live", "t-gone"} {
		require.NoError(t, st.CreateThread(ctx, agent.Thread{ID: id, Owner: "admin@example.com", Machine: "m1", MachineName: "box",
			SSHUser: "dev", Cwd: "/w", Agent: agent.KindClaude, PermMode: agent.ModeAuto, Status: agent.ThreadIdle, CreatedAt: 1, UpdatedAt: 1}))
	}
	at := now.UnixMilli()
	_, err = st.CommitBatch(ctx, "t-gone", store.Batch{ThreadPatch: &store.ThreadPatch{DeletingAt: &at}})
	require.NoError(t, err)
	require.NoError(t, st.Close())

	var out, errOut strings.Builder
	require.Equal(t, 1, forgetThreads(state, []string{"t-live"}, now, &out, &errOut), "a thread not being deleted")
	require.Contains(t, errOut.String(), "not being deleted")
	errOut.Reset()
	require.Equal(t, 1, forgetThreads(state, []string{"t-none"}, now, &out, &errOut), "a missing thread")
	require.Equal(t, 0, forgetThreads(state, []string{"t-gone"}, now, &out, &errOut), errOut.String())
	require.Contains(t, out.String(), "forget the runner of t-gone on box")

	st, err = store.OpenSQLiteWithOptions(filepath.Join(state, "chat", "papaya.db"), store.SQLiteOptions{TrustedRoot: state})
	require.NoError(t, err)
	defer st.Close()
	audit, err := st.ListAudit(ctx, store.AuditFilter{})
	require.NoError(t, err)
	require.Len(t, audit, 1, "only the deleting thread's request is recorded")
	require.Equal(t, store.AuditEntry{At: at, Actor: "operator", Role: "operator", Action: threads.AuditDeleteForget,
		ThreadID: "t-gone", Target: "m1", Outcome: threads.OutcomeRequested}, audit[0])
}

// ownerReads answers resolveOwner's reads from a script: one (owner, known)
// per read, the last one repeated.
type ownerReads struct {
	answers []struct {
		owner string
		known bool
	}
	n int
}

func (o *ownerReads) read(context.Context) (string, bool, error) {
	a := o.answers[min(o.n, len(o.answers)-1)]
	o.n++
	return a.owner, a.known, nil
}

func scriptOwner(answers ...any) *ownerReads {
	o := &ownerReads{}
	for i := 0; i < len(answers); i += 2 {
		o.answers = append(o.answers, struct {
			owner string
			known bool
		}{answers[i].(string), answers[i+1].(bool)})
	}
	return o
}

// instantWait is the start-up schedule with a clock that never sleeps; waits
// counts the waits taken.
func instantWait(waits *int) ownerWait {
	return ownerWait{every: 500 * time.Millisecond, bound: 15 * time.Second, after: func(time.Duration) <-chan time.Time {
		*waits++
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}}
}

func TestResolveOwnerKnownAtOnce(t *testing.T) {
	var waits int
	o := scriptOwner("alice@example.com", true)
	owner, err := resolveOwner(context.Background(), o.read, true, instantWait(&waits))
	require.NoError(t, err)
	require.Equal(t, "alice@example.com", owner)
	require.Equal(t, 0, waits)
}

// The first start of a new image: the status does not name the owner for a
// moment, then does.
func TestResolveOwnerWaitsForAnOwnerNotKnownYet(t *testing.T) {
	var waits int
	o := scriptOwner("", false, "", false, "alice@example.com", true)
	owner, err := resolveOwner(context.Background(), o.read, true, instantWait(&waits))
	require.NoError(t, err)
	require.Equal(t, "alice@example.com", owner)
	require.Equal(t, 2, waits)
	require.Equal(t, 3, o.n)
}

// A tagged node belongs to no person, and no wait changes that: it fails at
// once with the tagged error, and goes on without an owner when a list of
// users is configured.
func TestResolveOwnerTaggedFailsAtOnce(t *testing.T) {
	var waits int
	o := scriptOwner("", true)
	_, err := resolveOwner(context.Background(), o.read, true, instantWait(&waits))
	require.ErrorIs(t, err, errTaggedNode)
	require.Equal(t, 0, waits)

	owner, err := resolveOwner(context.Background(), scriptOwner("", true).read, false, instantWait(&waits))
	require.NoError(t, err)
	require.Equal(t, "", owner)
	require.Equal(t, 0, waits)
}

// A status that never names the owner is asked every 500 ms for 15 s, then
// start-up fails (only the owner may use papaya) or goes on without one.
func TestResolveOwnerNeverKnownGivesUpAfterTheBound(t *testing.T) {
	var waits int
	o := scriptOwner("", false)
	_, err := resolveOwner(context.Background(), o.read, true, instantWait(&waits))
	require.ErrorIs(t, err, errOwnerUnknown)
	require.Equal(t, 30, waits)
	require.Equal(t, 31, o.n)

	waits = 0
	owner, err := resolveOwner(context.Background(), scriptOwner("", false).read, false, instantWait(&waits))
	require.NoError(t, err)
	require.Equal(t, "", owner)
	require.Equal(t, 30, waits)
}

func TestResolveOwnerStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	o := scriptOwner("", false)
	w := ownerWait{every: 500 * time.Millisecond, bound: 15 * time.Second, after: func(time.Duration) <-chan time.Time {
		cancel()
		return make(chan time.Time) // never fires: only the cancellation ends the wait
	}}
	_, err := resolveOwner(ctx, o.read, true, w)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, o.n)
}
