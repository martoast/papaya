package chatwire

import (
	"testing"

	"github.com/martoast/papaya/internal/runner"
)

// A Codex probe made with a hub account's token gives that account's
// windows; one without limits gives none.
func TestProbeLimits(t *testing.T) {
	r := runner.ProbeResult{Who: &runner.ProbeWho{Plan: "plus"}, Limits: &runner.ProbeLimits{
		Primary:   &runner.ProbeWindow{UsedPercent: 30, WindowMins: 300, ResetsAt: 1_800_000_000},
		Secondary: &runner.ProbeWindow{UsedPercent: 55, WindowMins: 10080},
	}}
	l, ok := probeLimits(r, 7)
	if !ok || l.Plan != "ChatGPT Plus" || len(l.Windows) != 2 || l.Windows[0].Kind != "session" || l.Windows[0].ResetsAt != 1_800_000_000_000 || l.Windows[1].UsedPercent != 55 {
		t.Fatalf("%+v %v", l, ok)
	}
	if _, ok := probeLimits(runner.ProbeResult{}, 7); ok {
		t.Fatal("no limits, a reading")
	}
}
