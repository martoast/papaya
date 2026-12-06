package chatwire

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/vault"
)

// A team member's chat never gets a pooled hub credential: no default hub
// account, and no token even when the thread names one
// (reviews/team-mode-requirements.md, "pooled provider access").
func TestMembersNeverGetPooledCredentials(t *testing.T) {
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault"), vault.Options{Now: func() int64 { return 1_000_000 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	in, err := v.Enroll("admin", vault.NewAccount{Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Claude 1", APIKey: "sk-ant-oat01-synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	h := hubCreds{v: v, machine: func(string) string { return "box" }, pooled: func(o string) bool { return o == "admin" }}
	if got := h.DefaultAccount(agent.KindClaude, "node:box", "admin"); got != agent.HubAccountPrefix+in.ID {
		t.Fatalf("the admin's default: %q", got)
	}
	if got := h.DefaultAccount(agent.KindClaude, "node:box", "member"); got != "" {
		t.Fatalf("a member got a default hub account: %q", got)
	}
	th := agent.Thread{ID: "t1", Owner: "member", Agent: agent.KindClaude, Machine: "node:box", Account: agent.HubAccountPrefix + in.ID}
	tok, _, err := h.Token(context.Background(), th, "p1")
	if tok != "" || !errors.Is(err, threads.ErrCredentialFinal) {
		t.Fatalf("a member's chat got a token: %q %v", tok, err)
	}
	th.Owner = "admin"
	if tok, _, err := h.Token(context.Background(), th, "p1"); err != nil || tok == "" {
		t.Fatalf("the admin's chat: %v", err)
	}
}
