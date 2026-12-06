package httpapi

import (
	"path/filepath"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/vault"
)

func TestValidateEffortAgainstModelEfforts(t *testing.T) {
	disc := providers.NewDiscoverer(providers.DiscovererConfig{})
	disc.Cache().Put(providers.FromProbe("hp", runner.ProbeResult{
		Driver: "codex",
		State:  runner.ProbeReady,
		Models: []runner.ProbeModel{
			{ID: "gpt-5.4", IsDefault: true, Efforts: []string{"none", "minimal", "low", "medium", "high", "xhigh"}},
			{ID: "gpt-5.3-codex", Efforts: []string{"low", "medium", "high"}},
		},
	}, 1000))

	c := &Chat{opts: ChatOptions{Providers: disc}}
	th := agent.Thread{Machine: "hp", Agent: "codex", Model: "gpt-5.4"}

	strPtr := func(s string) *string { return &s }

	for _, okEff := range []string{"", "none", "minimal", "low", "xhigh"} {
		if msg := c.validateEffort(th, agent.ClientCommand{Type: agent.CmdThreadSet, Effort: strPtr(okEff)}); msg != "" {
			t.Errorf("effort %q on gpt-5.4 unexpectedly rejected: %s", okEff, msg)
		}
	}
	if msg := c.validateEffort(th, agent.ClientCommand{Type: agent.CmdThreadSet, Effort: strPtr("max")}); msg == "" {
		t.Errorf("expected effort 'max' on gpt-5.4 to be rejected")
	}
	// Switching model + effort in the same command checks the new model's efforts.
	if msg := c.validateEffort(th, agent.ClientCommand{Type: agent.CmdThreadSet, Model: strPtr("gpt-5.3-codex"), Effort: strPtr("minimal")}); msg == "" {
		t.Errorf("expected effort 'minimal' on gpt-5.3-codex to be rejected")
	}
	if msg := c.validateEffort(th, agent.ClientCommand{Type: agent.CmdThreadSet, Model: strPtr("gpt-5.3-codex"), Effort: strPtr("high")}); msg != "" {
		t.Errorf("effort 'high' on gpt-5.3-codex unexpectedly rejected: %s", msg)
	}
}

func TestEnrichProvidersExpandsClaudeAccounts(t *testing.T) {
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault"), vault.Options{Now: func() int64 { return 1000 }})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	a1, err := v.Enroll("op", vault.NewAccount{Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Claude 1", APIKey: "tok1"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := v.Enroll("op", vault.NewAccount{Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Claude 2", APIKey: "tok2"})
	if err != nil {
		t.Fatal(err)
	}

	c := &Chat{opts: ChatOptions{ProviderAccounts: &AccountOptions{Vault: v}}}
	base := []providers.Provider{
		{Machine: "hp", Driver: agent.KindClaude, State: runner.ProbeReady, Models: []providers.Model{{ID: "opus", Label: "Opus"}}},
	}
	got := c.enrichProviders(base)
	if len(got) != 2 {
		t.Fatalf("expected 2 Claude entries (Claude 1, Claude 2; no This machine), got %d: %+v", len(got), got)
	}
	if got[0].Account != "hub:"+a1.ID || got[0].Label != "Claude 1" || got[0].State != runner.ProbeReady {
		t.Fatalf("unexpected entry 0: %+v", got[0])
	}
	if got[1].Account != "hub:"+a2.ID || got[1].Label != "Claude 2" || got[1].State != runner.ProbeReady {
		t.Fatalf("unexpected entry 1: %+v", got[1])
	}
	// Verify Vault.Rename updates label and enriched providers reflect it.
	if _, err := v.Rename("op", a1.ID, "Claude Work"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	got2 := c.enrichProviders(base)
	renamed := ""
	for _, p := range got2 {
		if p.Account == "hub:"+a1.ID {
			renamed = p.Label
		}
	}
	if renamed != "Claude Work" {
		t.Fatalf("expected renamed label 'Claude Work', got %q", renamed)
	}
	// Listed by label: "Claude 2" now comes before "Claude Work".
	if got2[0].Account != "hub:"+a2.ID {
		t.Fatalf("not ordered by label: %+v", got2)
	}
}
