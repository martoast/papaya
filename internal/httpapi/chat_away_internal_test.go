package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// An away turn is given what was said, never the owner's machine: no tool
// call, command, file change, path or output.
func TestAwayTranscriptIsTextOnly(t *testing.T) {
	mk := func(pos int64, typ string, v any) agent.Item {
		b, _ := json.Marshal(v)
		return agent.Item{ID: typ, Pos: pos, Type: typ, Payload: b}
	}
	items := []agent.Item{
		mk(1, agent.ItemUserMessage, agent.UserMessage{Text: "price the box"}),
		mk(2, agent.ItemCommand, map[string]any{"command": "cat /home/alex/secrets/.env", "output": "KEY=sk-live"}),
		mk(3, agent.ItemFileChange, map[string]any{"path": "/home/alex/boxly/app.go"}),
		mk(4, agent.ItemAssistantMessage, agent.AssistantMessage{Text: "It is $1,200 MXN."}),
	}
	text, newest := awayTranscript(items, 0)
	if newest != 4 || !strings.Contains(text, "price the box") || !strings.Contains(text, "$1,200 MXN") {
		t.Fatalf("transcript: %q (%d)", text, newest)
	}
	for _, bad := range []string{"/home/alex", ".env", "sk-live", "app.go"} {
		if strings.Contains(text, bad) {
			t.Fatalf("the transcript carries %q: %q", bad, text)
		}
	}
	if more, _ := awayTranscript(items, 4); more != "" {
		t.Fatalf("nothing after the cursor: %q", more)
	}
}
