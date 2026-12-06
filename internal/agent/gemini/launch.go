// Package gemini drives Antigravity CLI (`agy acp`) over Agent Client Protocol
// (ACP JSON-RPC 2.0 over stdio, one JSON object per line).
package gemini

import (
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// Adapter implements agent.Adapter for Gemini (Antigravity CLI).
type Adapter struct{}

func (Adapter) Kind() string { return agent.KindGemini }

// NewSessionID returns "": `agy acp` mints its own sessionId in session/new.
func (Adapter) NewSessionID() string { return "" }

func (Adapter) Capabilities() agent.Caps {
	return agent.Caps{Interrupt: true, Resume: true, LiveModelSwitch: true}
}

func checkMode(mode string) error {
	switch mode {
	case agent.ModeSupervised, "", agent.ModeAcceptEdits, agent.ModeAuto, agent.ModeFull, agent.ModePlan:
		return nil
	default:
		return fmt.Errorf("gemini: unknown permission mode %q", mode)
	}
}

var unsetEnv = []string{
	"TMUX", "TMUX_PANE", "STY", "ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID",
	"GEMINI_API_KEY", "GOOGLE_API_KEY",
}

// LaunchSpec builds the runner spec that starts `agy acp`.
func (Adapter) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	if t.Cwd == "" {
		return runner.Spec{}, fmt.Errorf("gemini: thread %s has no folder", t.ID)
	}
	if err := checkMode(t.PermMode); err != nil {
		return runner.Spec{}, err
	}
	if t.PermMode == agent.ModeFull && !opt.AllowFullAccess {
		return runner.Spec{}, fmt.Errorf("gemini: full access for thread %s needs explicit authorization", t.ID)
	}

	argv := []string{"agy", "acp", "--disable-telemetry"}
	switch t.PermMode {
	case agent.ModeFull:
		argv = append(argv, "--dangerously-skip-permissions")
	case agent.ModeAuto:
		// agy acp's auto mode requires OS terminal sandbox; pairing --sandbox
		// with --dangerously-skip-permissions auto-approves within the sandbox.
		argv = append(argv, "--sandbox", "--dangerously-skip-permissions")
	}
	for _, dir := range opt.AddDirs {
		if dir != "" {
			argv = append(argv, "--add-dir", dir)
		}
	}

	env := map[string]string{}
	agent.PapayaEnv(t, env)
	spec := runner.Spec{
		Thread:       t.ID,
		Agent:        agent.KindGemini,
		Argv:         argv,
		Cwd:          t.Cwd,
		Env:          env,
		UnsetEnv:     unsetEnv,
		IdleCloseSec: runner.DefaultIdleCloseSec,
	}
	if _, hub := agent.HubAccountID(t.Account); hub {
		// Run agy in the thread's own private HOME so the runner writes the
		// access-token-only file at $HOME/.gemini/antigravity-cli/antigravity-oauth-token.
		env["HOME"] = runner.AgentHomePlaceholder
		spec.CredSocket = true
	}
	return spec, nil
}

// NewSession wraps one thread's stream.
func (Adapter) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return newSession(t, w)
}
