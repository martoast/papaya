package claude

import (
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// A turn's end reports the context its last own model call carried and
// that model's window (the Conductor's rotation reads them).
func TestTurnEndReportsContext(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_test"}, nopWriter{})
	tokens, window := 0, 0
	for _, l := range load(t, "testdata/01-plain-tool.ndjson") {
		ups, err := s.Apply(l)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range ups {
			if u.Thread != nil && u.Thread.ContextTokens != nil {
				tokens = *u.Thread.ContextTokens
				if u.Thread.ContextWindow != nil {
					window = *u.Thread.ContextWindow
				}
			}
		}
	}
	if tokens != 43640 || window != 1000000 {
		t.Fatalf("context %d of %d, want 43640 of 1000000", tokens, window)
	}
}
