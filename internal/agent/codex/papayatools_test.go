package codex

import (
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

func TestLaunchSpecPapayaTools(t *testing.T) {
	th := testThread(agent.ModeAuto)
	th.Name = "Neon"
	spec, err := Adapter{}.LaunchSpec(th, agent.LaunchOptions{PapayaTools: true})
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(spec.Argv, "\n")
	for _, want := range []string{
		`mcp_servers.papaya.command="` + runner.RunnerPlaceholder + `"`,
		`mcp_servers.papaya.args=["mcp","--thread","t_test"]`,
		`mcp_servers.papaya.env_vars=["PAPAYA_MCP_TOKEN","PAPAYA_MCP_PROC","PAPAYA_MCP_SOCK"]`,
		`mcp_servers.papaya.default_tools_approval_mode="approve"`,
		`mcp_servers.papaya.omit_tools_from=["code_mode","deferred"]`,
		`mcp_servers.papaya.tool_timeout_sec=660`,
	} {
		if !strings.Contains(argv, "-c\n"+want) {
			t.Errorf("missing -c %s in\n%s", want, argv)
		}
	}
	if spec.Env["PAPAYA_FROM"] != "Neon" || spec.Env["PAPAYA_THREAD"] != "t_test" {
		t.Errorf("env %v", spec.Env)
	}
	// Off: no server, the identity still set.
	spec, _ = Adapter{}.LaunchSpec(th, agent.LaunchOptions{})
	if strings.Contains(strings.Join(spec.Argv, " "), "mcp_servers") {
		t.Errorf("tools offered while off: %v", spec.Argv)
	}
}
