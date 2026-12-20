package httpapi

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/threads/memstore"
	"github.com/martoast/papaya/internal/vault"
)

// A teammate's row on a shared chat is let through only while that very
// teammate is its collaborator: the sender is in the principal
// ("linked:local:<login>"), never "any collaborator of the chat".
func TestLocalSharedRowsKeyedOnTheSender(t *testing.T) {
	ctx := context.Background()
	mem := memstore.New()
	c := NewChat(ChatOptions{Store: mem})
	defer c.Close()
	s := New(nil, nil, nil, nil, Options{})
	s.EnableChat(c)
	th := agent.Thread{ID: "t1", Owner: "alex", Machine: "m", Agent: agent.KindClaude, Status: agent.ThreadIdle}
	if err := mem.CreateThread(ctx, th); err != nil {
		t.Fatal(err)
	}
	if err := mem.AddShare(ctx, agent.Share{ID: "sh1", Owner: "alex", Kind: "thread", TargetID: "t1", LinkID: localShareLink, Login: "vel", Role: agent.ShareCollaborator}); err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]bool{
		"linked:local:vel": true,  // the collaborator herself
		"linked:local:bob": false, // anyone else, though a share exists
		"linked:local":     false, // no sender named
	} {
		if got := s.fedRowAllowed(ctx, threads.DispatchInfo{ThreadID: "t1", Login: login}); got != want {
			t.Errorf("%s: allowed %v, want %v", login, got, want)
		}
	}
	if err := mem.DeleteShare(ctx, "sh1"); err != nil {
		t.Fatal(err)
	}
	if s.fedRowAllowed(ctx, threads.DispatchInfo{ThreadID: "t1", Login: "linked:local:vel"}) {
		t.Error("a row of hers once the share is gone")
	}
}

// Each person's picker lists the hub's accounts (an admin's) and their own
// accounts, never another person's (P1).
func TestProvidersFilteredPerPerson(t *testing.T) {
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault"), vault.Options{Now: func() int64 { return 1 }})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	enroll := func(owner, label string) string {
		in, err := v.Enroll("x", vault.NewAccount{Owner: owner, Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: label, APIKey: "sk-ant-oat01-" + label + "-0123456789"})
		if err != nil {
			t.Fatal(err)
		}
		return agent.HubAccountPrefix + in.ID
	}
	hub, vel, bob := enroll("", "hub"), enroll("vel", "vel"), enroll("bob", "bob")
	c := NewChat(ChatOptions{Store: memstore.New(), ProviderAccounts: &AccountOptions{Vault: v}})
	defer c.Close()
	s := New(nil, nil, nil, nil, Options{})
	s.EnableChat(c)
	list := []providers.Provider{{Driver: agent.KindClaude, Account: hub}, {Driver: agent.KindClaude, Account: vel}, {Driver: agent.KindClaude, Account: bob}, {Driver: agent.KindCodex}}
	var got []string
	for _, p := range c.providersFor(list, "vel") {
		got = append(got, p.Account)
	}
	if !slices.Equal(got, []string{hub, vel, ""}) {
		t.Fatalf("vel's picker: %q", got)
	}
}
