package claude

import (
	"slices"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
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

// An OpenRouter account (a gateway, Alex 2026-12-14): Claude Code talks to
// the gateway, and the key is handed over the same pipe as an API key: never
// in env (only the base URL is), argv or on disk.
func TestLaunchSpecGatewayAccount(t *testing.T) {
	spec, err := (Adapter{}).LaunchSpec(agent.Thread{
		ID: "t1", Agent: agent.KindClaude, Account: "hub:acct_or", Cwd: "/tmp/work", Model: "z-ai/glm-5.3",
		NativeSessionID: "11111111-1111-4111-8111-111111111111", PermMode: agent.ModeAuto,
	}, agent.LaunchOptions{Gateway: "https://openrouter.ai/api"})
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	if !spec.CredSocket || spec.CredPipeEnv != "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR" {
		t.Fatalf("cred: socket %v, pipe env %q", spec.CredSocket, spec.CredPipeEnv)
	}
	if spec.Env["ANTHROPIC_BASE_URL"] != "https://openrouter.ai/api" {
		t.Fatalf("base URL %q", spec.Env["ANTHROPIC_BASE_URL"])
	}
	// Never the machine's config dir: its Claude sign-in would be sent to the
	// gateway instead of the key.
	if spec.Env["CLAUDE_CONFIG_DIR"] != runner.AgentHomePlaceholder {
		t.Fatalf("config dir %q, want the chat's own home", spec.Env["CLAUDE_CONFIG_DIR"])
	}
	if _, ok := spec.Env["CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH"]; ok {
		t.Fatal("an API key has no OAuth sign-in to refresh")
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, ok := spec.Env[k]; ok || !slices.Contains(spec.UnsetEnv, k) {
			t.Fatalf("%s must be unset, never set", k)
		}
	}
	if !slices.Contains(spec.Argv, "z-ai/glm-5.3") {
		t.Fatalf("the model is not passed: %v", spec.Argv)
	}
	// No gateway: the base URL the machine may have is unset, never inherited.
	plain, _ := (Adapter{}).LaunchSpec(agent.Thread{ID: "t1", Agent: agent.KindClaude, Account: "hub:acct_c1", Cwd: "/tmp/work",
		NativeSessionID: "11111111-1111-4111-8111-111111111111", PermMode: agent.ModeAuto}, agent.LaunchOptions{})
	if _, ok := plain.Env["ANTHROPIC_BASE_URL"]; ok || !slices.Contains(plain.UnsetEnv, "ANTHROPIC_BASE_URL") || plain.CredPipeEnv != "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" {
		t.Fatalf("an Anthropic account: %+v", plain.Env)
	}
}
