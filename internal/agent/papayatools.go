package agent

import "github.com/martoast/papaya/internal/runner"

// The Papaya MCP server every agent kind is offered (LaunchOptions.PapayaTools):
// `papaya-runner mcp`, which the runner bridges to the hub over the thread's
// own socket. Nothing secret is named here: the runner gives the process its
// per-process token in the environment (PAPAYA_MCP_TOKEN, PAPAYA_MCP_PROC,
// PAPAYA_MCP_SOCK), and the server finds the runner by PAPAYA_MCP_SOCK.
const (
	// PapayaToolsServer is the server's name; its tools are mcp__papaya__* to
	// Claude and papaya.* to Codex.
	PapayaToolsServer = "papaya"

	// PapayaToolTimeoutSec bounds one tool call on the agent's side:
	// wait_for_agent may wait 10 minutes, and the runner allows 11.
	PapayaToolTimeoutSec = 11 * 60
)

// PapayaToolsEnv names the variables the server process needs from the
// agent's environment (an agent that filters what its MCP servers inherit
// must pass these on).
var PapayaToolsEnv = []string{"PAPAYA_MCP_TOKEN", "PAPAYA_MCP_PROC", "PAPAYA_MCP_SOCK"}

// PapayaToolsArgs are the server's arguments after the runner executable.
// --thread is the fallback for a runner that does not set PAPAYA_MCP_SOCK.
func PapayaToolsArgs(threadID string) []string {
	return []string{"mcp", "--thread", threadID}
}

// PapayaToolsCommand is the runner executable as an argument placeholder
// (replaced by the runner in Spec.Argv only).
const PapayaToolsCommand = runner.RunnerPlaceholder

// PapayaEnv is the non-secret identity every agent process gets, so that a
// `papaya-say` run from the agent's shell signs as this chat: PAPAYA_FROM is
// the thread's name (its id when it has none), PAPAYA_THREAD its id.
func PapayaEnv(t Thread, env map[string]string) {
	from := t.Name
	if from == "" {
		from = t.ID
	}
	env["PAPAYA_FROM"] = from
	env["PAPAYA_THREAD"] = t.ID
}
