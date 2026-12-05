// Package codex drives OpenAI Codex over `codex app-server`: JSON-RPC without
// the "jsonrpc" field, one message per line (docs/chat/19-providers.md
// section 19.3). Verified against codex app-server 0.160.1 (testdata).
package codex

import (
	"encoding/json"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// Adapter implements agent.Adapter for Codex.
type Adapter struct{}

func (Adapter) Kind() string { return agent.KindCodex }

// NewSessionID returns "": Codex mints the id of its thread. It arrives in
// the answer to thread/start and is reported in a ThreadDelta; lines built
// before then name it with agent.SessionPlaceholder.
func (Adapter) NewSessionID() string { return "" }

func (Adapter) Capabilities() agent.Caps {
	// Declared only what is built and proven. Images and questions are not;
	// the permission mode is fixed when the chat starts, and the model comes
	// with each message, so neither is switched live.
	return agent.Caps{Interrupt: true, Resume: true}
}

// policy is what one Papaya permission mode means to Codex
// (docs/chat/19-providers.md, "Permission modes").
type policy struct {
	approval any    // approvalPolicy: a string, or the granular object
	reviewer string // approvalsReviewer
	sandbox  string // sandboxPolicy.type, on turn/start
	start    string // sandbox, on thread/start and thread/resume
}

func policyFor(mode string) (policy, error) {
	switch mode {
	case agent.ModeSupervised, "":
		return policy{"untrusted", "user", "readOnly", "read-only"}, nil
	case agent.ModeAcceptEdits:
		return policy{"on-request", "user", "workspaceWrite", "workspace-write"}, nil
	case agent.ModeAuto:
		return policy{"on-request", "auto_review", "workspaceWrite", "workspace-write"}, nil
	case agent.ModeFull:
		// "never" would also reject browser and app prompts before the client
		// sees them, so full access uses the granular policy.
		granular := map[string]any{"granular": map[string]any{"mcp_elicitations": true, "rules": false, "sandbox_approval": false}}
		return policy{granular, "user", "dangerFullAccess", "danger-full-access"}, nil
	case agent.ModePlan:
		return policy{}, fmt.Errorf("codex: plan mode is not supported")
	}
	return policy{}, fmt.Errorf("codex: unknown permission mode %q", mode)
}

// modelID is the model to name on the wire, "" when the thread has none: the
// sentinel "default" is never sent.
func modelID(model string) string {
	if model == "default" {
		return ""
	}
	return model
}

// unsetEnv are variables a new agent must not inherit: those of a terminal
// multiplexer, and ambient OpenAI credentials the account did not configure.
var unsetEnv = []string{
	"TMUX", "TMUX_PANE", "STY", "ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID",
	"OPENAI_API_KEY", "OPENAI_BASE_URL",
}

// LaunchSpec builds the runner spec that starts the thread's app-server. The
// process is the same for a new and a resumed thread: which of the two it is
// goes in the lines OpenSession writes, as do the model and the permission
// mode. The mode is still checked here, so a thread that may not run in its
// mode is never started.
func (Adapter) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	if t.Cwd == "" {
		return runner.Spec{}, fmt.Errorf("codex: thread %s has no folder", t.ID)
	}
	if _, err := policyFor(t.PermMode); err != nil {
		return runner.Spec{}, err
	}
	if t.PermMode == agent.ModeFull && !opt.AllowFullAccess {
		// Full access is never implied by a stored mode alone: the caller must
		// have checked that this thread's owner may run it here.
		return runner.Spec{}, fmt.Errorf("codex: full access for thread %s needs explicit authorization", t.ID)
	}
	env := map[string]string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE": "Papaya"}
	spec := runner.Spec{
		Thread:       t.ID,
		Agent:        agent.KindCodex,
		Argv:         []string{"codex", "app-server"},
		Cwd:          t.Cwd,
		Env:          env,
		UnsetEnv:     unsetEnv,
		IdleCloseSec: runner.DefaultIdleCloseSec,
	}
	switch _, hub := agent.HubAccountID(t.Account); {
	case hub:
		// A sign-in the hub holds: Codex runs in the thread's own private
		// home (no auth.json, its own history) and asks the runner for a
		// token with a command, whenever it wants one. The token never
		// touches the machine's disk, the environment or the spec.
		env["CODEX_HOME"] = runner.AgentHomePlaceholder
		spec.Argv = append(spec.Argv, tokenProviderArgs(runner.RunnerPlaceholder, runner.CredSocketPlaceholder)...)
		spec.CredSocket = true
	case t.Account != "":
		env["CODEX_HOME"] = t.Account
	}
	return spec, nil
}

// tokenProviderID is the model provider a hub-account thread runs with. Codex
// writes it into its session files and needs it unchanged to resume one.
const tokenProviderID = "openai_token_sharing"

// tokenProviderArgs are the -c overrides that make Codex take its token from
// `<runner> token <socket>` (a documented Codex setting: a model provider
// whose auth is a command) against the OpenAI API, instead of from its own
// ChatGPT sign-in. Codex runs the command about every 30 seconds.
func tokenProviderArgs(runnerExe, socket string) []string {
	cmd, _ := json.Marshal(runnerExe)
	args, _ := json.Marshal([]string{"token", socket})
	vals := []string{
		`model_provider="` + tokenProviderID + `"`,
		`model_providers.` + tokenProviderID + `={name="OpenAI Token Sharing",base_url="https://api.openai.com/v1",` +
			`model_catalog_url="https://api.openai.com/v1/models",wire_api="responses",requires_openai_auth=false,` +
			`supports_websockets=false,auth={command=` + string(cmd) + `,args=` + string(args) + `,timeout_ms=80000,refresh_interval_ms=30000}}`,
		"features.api_key_model_discovery=true",
	}
	out := make([]string, 0, 2*len(vals))
	for _, v := range vals {
		out = append(out, "-c", v)
	}
	return out
}

// NewSession wraps one thread's stream.
func (Adapter) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return newSession(t, w)
}
