package httpapi

import (
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/runner"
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
