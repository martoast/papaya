// Package claude drives Claude Code over its stream-json protocol
// (docs/chat/02-protocols.md sections 2.1 and 2.1b).
package claude

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// Adapter implements agent.Adapter for Claude Code.
type Adapter struct{}

func (Adapter) Kind() string { return agent.KindClaude }

// NewSessionID returns a random UUID, the form --session-id requires.
func (Adapter) NewSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; an all-zero id
		// would be refused by the CLI as already in use, which is visible.
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (Adapter) Capabilities() agent.Caps {
	return agent.Caps{
		Steer: true, Interrupt: true, Resume: true, Images: true, Documents: true,
		Subagents: true, Plans: true, Questions: true,
		LiveModelSwitch: true, LiveModeSwitch: true, MCP: true,
	}
}

// nativeMode maps Papaya's permission modes to Claude Code's.
func nativeMode(mode string) (string, error) {
	switch mode {
	case agent.ModeSupervised, "":
		return "default", nil
	case agent.ModeAcceptEdits:
		return "acceptEdits", nil
	case agent.ModeAuto:
		return "auto", nil
	case agent.ModeFull:
		return "bypassPermissions", nil
	case agent.ModePlan:
		return "plan", nil
	}
	return "", fmt.Errorf("claude: unknown permission mode %q", mode)
}

// papayaMode is the reverse of nativeMode; unknown native modes map to "".
func papayaMode(native string) string {
	switch native {
	case "default", "manual":
		return agent.ModeSupervised
	case "acceptEdits":
		return agent.ModeAcceptEdits
	case "auto":
		return agent.ModeAuto
	case "bypassPermissions":
		return agent.ModeFull
	case "plan":
		return agent.ModePlan
	}
	return ""
}

// unsetEnv are variables a new agent must not inherit: they would make it
// believe it is running inside another agent or terminal multiplexer.
var unsetEnv = []string{
	"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_PID",
	"CLAUDE_EFFORT", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN",
	"CLAUDE_CODE_BRIDGE_SESSION_ID", "CLAUDE_CODE_CHILD_NOTES_DIR",
	"CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_EXECPATH",
	"TMUX", "TMUX_PANE", "STY", "ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID",
}

// LaunchSpec builds the runner spec that starts or resumes the thread's agent.
// The first launch passes --session-id; once a turn has been stored
// (NativeOpened) every launch passes --resume. That choice never depends on
// whether a process happens to be alive (docs/chat/06 section 6.2).
func (Adapter) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	if t.NativeSessionID == "" {
		return runner.Spec{}, fmt.Errorf("claude: thread %s has no session id", t.ID)
	}
	if t.Cwd == "" {
		return runner.Spec{}, fmt.Errorf("claude: thread %s has no folder", t.ID)
	}
	mode, err := nativeMode(t.PermMode)
	if err != nil {
		return runner.Spec{}, err
	}
	if t.PermMode == agent.ModeFull && !opt.AllowFullAccess {
		// Full access is never implied by a stored mode alone: the caller must
		// have checked that this thread's owner may run it here.
		return runner.Spec{}, fmt.Errorf("claude: full access for thread %s needs explicit authorization", t.ID)
	}
	argv := []string{
		"claude",
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--permission-prompt-tool", "stdio",
		"--permission-mode", mode,
	}
	if t.NativeOpened {
		argv = append(argv, "--resume", t.NativeSessionID)
	} else {
		argv = append(argv, "--session-id", t.NativeSessionID)
	}
	if t.Model != "" {
		argv = append(argv, "--model", t.Model)
	}
	if t.Effort != "" {
		argv = append(argv, "--effort", t.Effort)
	}
	if opt.AllowFullAccess {
		argv = append(argv, "--allow-dangerously-skip-permissions")
	}
	for _, d := range opt.AddDirs {
		argv = append(argv, "--add-dir", d)
	}
	if opt.PapayaTools {
		argv = append(argv, papayaToolsArgs(t.ID)...)
	}
	if t.Conductor {
		argv = append(argv, conductorArgs...)
	}
	env := map[string]string{"CLAUDE_CODE_ENTRYPOINT": "papaya"}
	agent.PapayaEnv(t, env)
	unset := append([]string(nil), unsetEnv...)
	spec := runner.Spec{
		Thread:       t.ID,
		Agent:        agent.KindClaude,
		Argv:         argv,
		Cwd:          t.Cwd,
		Env:          env,
		UnsetEnv:     unset,
		IdleCloseSec: runner.DefaultIdleCloseSec,
	}
	if _, hub := agent.HubAccountID(t.Account); hub {
		// Hub-vault Claude account: deliver the setup-token via an inherited
		// pipe fd (never env value, argv, or disk), keep the machine's own
		// ~/.claude config dir (or imported profile dir) so settings/MCP/skills/sessions
		// stay intact, and set entrypoint=local-agent + SDK OAuth refresh flag so
		// Claude refuses to fall back to the machine's saved login on 401.
		env["CLAUDE_CODE_ENTRYPOINT"] = "local-agent"
		env["CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH"] = "1"
		spec.UnsetEnv = append(spec.UnsetEnv, "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL")
		spec.CredSocket = true
		spec.CredPipeEnv = "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"
		if opt.Gateway != "" {
			// A gateway's key (OpenRouter, Alex 2026-12-14): Claude Code
			// talks to the gateway, the key handed over the same pipe as an
			// API key (never env, argv or disk), and there is no OAuth
			// sign-in to refresh.
			env["ANTHROPIC_BASE_URL"] = opt.Gateway
			delete(env, "CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH")
			spec.CredPipeEnv = "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR"
		}
		if t.ConfigDir != "" {
			env["CLAUDE_CONFIG_DIR"] = t.ConfigDir
		}
		if opt.Gateway != "" {
			// The chat's own private home as Claude Code's config dir: with
			// the machine's, Claude Code prefers the machine's Claude sign-in
			// over the key on the pipe and sends THAT to the gateway (seen
			// 2026-12-14: the HP's Claude token reached OpenRouter). The
			// thread's home holds no sign-in, and its sessions for resume.
			env["CLAUDE_CONFIG_DIR"] = runner.AgentHomePlaceholder
		}
		if t.Payer != "" && t.Payer != t.Owner {
			// A teammate's own account (P1): its own config dir (the
			// runner's agent home for that payer, Spec.AgentHomeKey), so
			// it neither reads the owner's settings, hooks, MCP servers and
			// sessions nor leaves its sign-in there. It starts empty; the
			// conversation reaches it by handoff, not by resume.
			env["CLAUDE_CONFIG_DIR"] = runner.AgentHomePlaceholder
		}
	} else if t.ConfigDir != "" {
		env["CLAUDE_CONFIG_DIR"] = t.ConfigDir
	} else if t.Account != "" && t.Account != agent.AccountMachine {
		env["CLAUDE_CONFIG_DIR"] = t.Account
	}
	return spec, nil
}

// conductorArgs leave a Conductor (agent.Thread.Conductor) no tools of its
// own: no built-in tools (Bash, files, web), no MCP server but Papaya's, no
// skills or slash commands. It gets work done only through the person's
// agents (Papaya's tools), never by doing it itself (Alex, 2026-12-07).
var conductorArgs = []string{"--tools", "", "--strict-mcp-config", "--disable-slash-commands"}

// papayaToolsArgs add the Papaya MCP server (stdio, `papaya-runner mcp`) to
// the agent's own servers (not --strict-mcp-config: the person's servers
// stay) and pre-approve its tools: they are Papaya's own and open nothing.
// The runner replaces the placeholder inside the JSON already escaped.
func papayaToolsArgs(threadID string) []string {
	args, _ := json.Marshal(agent.PapayaToolsArgs(threadID))
	// The bridge's per-process credentials are passed by NAME: Claude
	// expands ${VAR} from its own environment when it starts the server, so
	// no value is ever in argv. Needed because some entrypoints (local-agent,
	// which hub accounts use) start stdio servers with a minimal environment
	// that drops everything else.
	env := map[string]string{}
	for _, k := range agent.PapayaToolsEnv {
		env[k] = "${" + k + "}"
	}
	envJSON, _ := json.Marshal(env)
	cfg := `{"mcpServers":{"` + agent.PapayaToolsServer + `":{"type":"stdio","command":"` + agent.PapayaToolsCommand +
		`","args":` + string(args) + `,"env":` + string(envJSON) + `}}}`
	return []string{"--mcp-config", cfg, "--allowedTools", "mcp__" + agent.PapayaToolsServer}
}

// NewSession wraps one thread's stream.
func (Adapter) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return newSession(t, w)
}
