package claude

import (
	"slices"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func TestLaunchSpecHubAccountUsesPipeFD(t *testing.T) {
	spec, err := (Adapter{}).LaunchSpec(agent.Thread{
		ID:              "t1",
		Agent:           agent.KindClaude,
		Account:         "hub:acct_c1",
		Cwd:             "/tmp/work",
		NativeSessionID: "11111111-1111-4111-8111-111111111111",
		PermMode:        agent.ModeAuto,
	}, agent.LaunchOptions{})
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	if !spec.CredSocket {
		t.Fatalf("expected CredSocket=true")
	}
	if spec.CredPipeEnv != "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" {
		t.Fatalf("CredPipeEnv = %q, want CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", spec.CredPipeEnv)
	}
	if _, hasDir := spec.Env["CLAUDE_CONFIG_DIR"]; hasDir {
		t.Fatalf("CLAUDE_CONFIG_DIR must not be set for hub Claude accounts (got %q)", spec.Env["CLAUDE_CONFIG_DIR"])
	}

	// Imported profile session with a hub Claude account preserves ConfigDir so --resume finds the jsonl.
	specProf, err := (Adapter{}).LaunchSpec(agent.Thread{
		ID:              "t1",
		Agent:           agent.KindClaude,
		Account:         "hub:acct_c2",
		ConfigDir:       "/home/hp/.claude-profiles/account2",
		Cwd:             "/tmp/work",
		NativeSessionID: "11111111-1111-4111-8111-111111111111",
		NativeOpened:    true,
		PermMode:        agent.ModeAuto,
	}, agent.LaunchOptions{})
	if err != nil {
		t.Fatalf("LaunchSpec profile: %v", err)
	}
	if specProf.Env["CLAUDE_CONFIG_DIR"] != "/home/hp/.claude-profiles/account2" || !specProf.CredSocket {
		t.Fatalf("expected CLAUDE_CONFIG_DIR + CredSocket for imported profile on hub account, got %+v", specProf)
	}
	if spec.Env["CLAUDE_CODE_ENTRYPOINT"] != "local-agent" || spec.Env["CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH"] != "1" {
		t.Fatalf("expected no-fallback env flags, got %+v", spec.Env)
	}
	for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if !slices.Contains(spec.UnsetEnv, k) {
			t.Fatalf("expected %s in UnsetEnv, got %v", k, spec.UnsetEnv)
		}
	}
}
