package gemini

import (
	"os/exec"
	"strings"
	"testing"
)

// The ACP server line names no placeholder: a shell runs the runner by the
// path in PAPAYA_RUNNER_EXE, with the thread id quoted.
func TestPapayaToolsServerRunsTheRunner(t *testing.T) {
	srv := papayaToolsServer("t_a'b c")
	if srv["name"] != "papaya" || srv["command"] != "/bin/sh" {
		t.Fatalf("server %v", srv)
	}
	args := srv["args"].([]string)
	cmd := exec.Command("/bin/sh", args...)
	cmd.Env = []string{"PAPAYA_RUNNER_EXE=/bin/echo"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "mcp --thread t_a'b c" {
		t.Errorf("ran %q", got)
	}
}
