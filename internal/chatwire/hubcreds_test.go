package chatwire

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/vault"
)

func TestHubCreds(t *testing.T) {
	var now atomic.Int64
	now.Store(1_000_000)
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault"), vault.Options{Now: now.Load})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	expires := now.Load() + time.Hour.Milliseconds()
	in, err := v.Enroll("alex", vault.NewAccount{Driver: "codex", Kind: vault.KindSubscription, Label: "ChatGPT",
		RefreshToken: "R0", AccessToken: "A0", ExpiresAt: expires, ClientID: "oaiapp_x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SetGrant("alex", in.ID, "box", true); err != nil {
		t.Fatal(err)
	}
	var rotations atomic.Int64
	h := hubCreds{
		v: v,
		refresh: func(_ context.Context, st vault.Stored) (vault.Rotation, error) {
			rotations.Add(1)
			if st.ClientID != "oaiapp_x" {
				t.Errorf("refreshed with client %q", st.ClientID)
			}
			return vault.Rotation{Outcome: vault.Rotated, RefreshToken: "R1", AccessToken: "A1", ExpiresAt: now.Load() + time.Hour.Milliseconds()}, nil
		},
		machine: func(key string) string {
			if key == "node:box" {
				return "box"
			}
			return ""
		},
	}
	th := agent.Thread{ID: "t1", Machine: "node:box", Account: agent.HubAccountPrefix + in.ID}
	ctx := context.Background()

	// First hand-over: issued, no rotation while the token is good.
	tok, exp, err := h.Token(ctx, th, "p1")
	if err != nil || tok != "A0" || exp != expires || rotations.Load() != 0 {
		t.Fatalf("first: %q %d %v (%d rotations)", tok, exp, err, rotations.Load())
	}
	// The manager's refresh, 5 minutes before the expiry: a new token.
	now.Store(expires - (5 * time.Minute).Milliseconds())
	tok, _, err = h.Token(ctx, th, "p1")
	if err != nil || tok != "A1" || rotations.Load() != 1 {
		t.Fatalf("refresh: %q %v (%d rotations)", tok, err, rotations.Load())
	}
	// Released: the next call for that process is a new issue, still fine.
	h.Release(th, "p1")
	if tok, _, err = h.Token(ctx, th, "p1"); err != nil || tok != "A1" {
		t.Fatalf("after release: %q %v", tok, err)
	}

	final := func(name string, th agent.Thread, words string) {
		t.Helper()
		_, _, err := h.Token(ctx, th, "p9")
		if !errors.Is(err, threads.ErrCredentialFinal) || !strings.Contains(err.Error(), words) {
			t.Errorf("%s: %v", name, err)
		}
	}
	final("an unknown machine", agent.Thread{ID: "t2", Machine: "node:elsewhere", Account: th.Account}, "configured machines")
	final("not a hub account", agent.Thread{ID: "t3", Machine: "node:box", Account: ""}, "does not name a hub account")
	final("an unknown account", agent.Thread{ID: "t4", Machine: "node:box", Account: agent.HubAccountPrefix + "acct_nope"}, "removed")
	if _, err := v.SetGrant("alex", in.ID, "box", false); err != nil {
		t.Fatal(err)
	}
	final("the grant taken away", th, "not allowed on box")
	if _, err := v.SetGrant("alex", in.ID, "box", true); err != nil {
		t.Fatal(err)
	}

	// A rotation the provider refused: a new sign-in is needed, and says so.
	h.refresh = func(context.Context, vault.Stored) (vault.Rotation, error) {
		return vault.Rotation{Outcome: vault.Rejected}, errors.New("refresh_token_reused")
	}
	now.Store(now.Load() + 2*time.Hour.Milliseconds())
	final("a refused rotation", th, "needs a new sign-in")

	// A failure that may pass is not final.
	in2, _ := v.Enroll("alex", vault.NewAccount{Driver: "codex", Kind: vault.KindSubscription, Label: "Other",
		RefreshToken: "R0", AccessToken: "A0", ExpiresAt: 1, ClientID: "oaiapp_y"})
	v.SetGrant("alex", in2.ID, "box", true)
	h.refresh = func(context.Context, vault.Stored) (vault.Rotation, error) {
		return vault.Rotation{Outcome: vault.NotRotated}, errors.New("no connection")
	}
	_, _, err = h.Token(ctx, agent.Thread{ID: "t5", Machine: "node:box", Account: agent.HubAccountPrefix + in2.ID}, "p1")
	if err == nil || errors.Is(err, threads.ErrCredentialFinal) {
		t.Fatalf("a passing failure: %v", err)
	}
}
