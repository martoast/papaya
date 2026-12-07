package threads

import (
	"strings"
	"testing"
)

// A spoken request is passed on at once: the agent never reads it back or
// waits for a yes (Alex, 2026-12-07); real approvals stay in the agent's own
// chat.
func TestVoiceNoteActsWithoutReadBack(t *testing.T) {
	for _, bad := range []string{"say back", "confirms", "act only after"} {
		if strings.Contains(voiceNote, bad) {
			t.Errorf("the voice note still asks for a read-back (%q): %s", bad, voiceNote)
		}
	}
	if !strings.Contains(voiceNote, "at once") || !strings.Contains(voiceNote, "own chat") {
		t.Errorf("voice note: %s", voiceNote)
	}
}
