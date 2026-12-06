package claude

import (
	"encoding/json"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

func TestLaunchSpecPapayaTools(t *testing.T) {
	th := agent.Thread{ID: "t1", Name: "Robin", Cwd: "/home/dev/work", NativeSessionID: "sid-1", PermMode: agent.ModeAuto}
	spec, err := Adapter{}.LaunchSpec(th, agent.LaunchOptions{PapayaTools: true})
	if err != nil {
		t.Fatal(err)
	}
	var cfg, allowed string
	for i, a := range spec.Argv {
		if a == "--mcp-config" && i+1 < len(spec.Argv) {
			cfg = spec.Argv[i+1]
		}
		if a == "--allowedTools" && i+1 < len(spec.Argv) {
			allowed = spec.Argv[i+1]
		}
	}
	var parsed struct {
		MCPServers map[string]struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(cfg), &parsed); err != nil {
		t.Fatalf("--mcp-config %q: %v", cfg, err)
	}
	p := parsed.MCPServers["papaya"]
	if p.Type != "stdio" || p.Command != runner.RunnerPlaceholder || len(p.Args) != 3 || p.Args[0] != "mcp" || p.Args[2] != "t1" {
		t.Errorf("server %+v", p)
	}
	if allowed != "mcp__papaya" {
		t.Errorf("allowed %q", allowed)
	}
	for _, a := range spec.Argv {
		if a == "--strict-mcp-config" {
			t.Error("the person's own MCP servers must stay")
		}
	}
	if spec.Env["PAPAYA_FROM"] != "Robin" || spec.Env["PAPAYA_THREAD"] != "t1" {
		t.Errorf("env %v", spec.Env)
	}
	off, _ := Adapter{}.LaunchSpec(th, agent.LaunchOptions{})
	for _, a := range off.Argv {
		if a == "--mcp-config" {
			t.Error("tools offered while off")
		}
	}
}
