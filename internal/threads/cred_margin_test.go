package threads

import (
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

func TestCredRefreshMarginByDriver(t *testing.T) {
	if got := credRefreshMarginFor(agent.KindGemini); got != 15*time.Minute {
		t.Fatalf("gemini refresh margin = %v, want 15m", got)
	}
	if got := credRefreshMarginFor(agent.KindCodex); got != 5*time.Minute {
		t.Fatalf("codex refresh margin = %v, want 5m", got)
	}
	if got := credRefreshMarginFor(agent.KindClaude); got != 5*time.Minute {
		t.Fatalf("claude refresh margin = %v, want 5m", got)
	}
}
