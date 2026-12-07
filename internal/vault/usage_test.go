package vault

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// The hub's usage read of a non-rotating sign-in (Google's): a stale access
// token is refreshed through the vault's own path, without any process
// holding it, and does not count as the account being used.
func TestUsageCredentialRefreshed(t *testing.T) {
	now := int64(1_000_000)
	v, err := Open(filepath.Join(t.TempDir(), "vault"), Options{Now: func() int64 { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	in, err := v.Enroll("alex", NewAccount{Driver: "gemini", Kind: KindSubscription, Label: "Google", RefreshToken: "R", AccessToken: "A0", ExpiresAt: now + 10_000})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	ref := func(_ context.Context, st Stored) (Rotation, error) {
		calls++
		if st.RefreshToken != "R" {
			t.Errorf("refresh token %q", st.RefreshToken)
		}
		return Rotation{Outcome: Rotated, AccessToken: "A1", ExpiresAt: now + 3_600_000}, nil
	}
	c, err := v.UsageCredentialRefreshed(context.Background(), in.ID, 300_000, ref)
	if err != nil || c.AccessToken != "A1" || calls != 1 {
		t.Fatalf("stale: %v %d", err, calls)
	}
	c, err = v.UsageCredentialRefreshed(context.Background(), in.ID, 300_000, ref)
	if err != nil || c.AccessToken != "A1" || calls != 1 {
		t.Fatalf("fresh again: %v %d", err, calls)
	}
	for _, i := range v.List() {
		if i.ID == in.ID && i.UsedAt != 0 {
			t.Fatal("a usage read counted as the account being used")
		}
	}
	if _, err := v.UsageCredentialRefreshed(context.Background(), "nope", 0, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	// A refresh the provider rejects ends the sign-in, as for an agent.
	now += 7_200_000
	if _, err := v.UsageCredentialRefreshed(context.Background(), in.ID, 300_000, func(context.Context, Stored) (Rotation, error) {
		return Rotation{Outcome: Rejected}, errors.New("invalid_grant")
	}); !errors.Is(err, ErrNeedsSignIn) {
		t.Fatalf("rejected: %v", err)
	}
	if _, err := v.UsageCredentialRefreshed(context.Background(), in.ID, 300_000, ref); !errors.Is(err, ErrNeedsSignIn) {
		t.Fatalf("after: %v", err)
	}
}
