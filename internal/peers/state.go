package peers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// chat_state: the chat's own agent reads what Papaya would hand the next
// model first, and keeps its notes part (internal/threads/state.go). Only the
// calling chat's: the thread is the connection's.

// StateBackend answers chat_state; notes nil only reads.
type StateBackend interface {
	ChatState(ctx context.Context, me agent.Thread, notes *string) (string, error)
}

func stateTool() map[string]any {
	return map[string]any{"name": "chat_state", "_meta": map[string]any{"anthropic/alwaysLoad": true},
		"description": "This chat's state, which Papaya gives any model that takes the chat over: the goal, the person's answers, open steps and files changed (Papaya fills those in), and the notes its agents keep. " +
			"With no arguments: read it. notes: replace the notes (the whole text each time): what was decided and why, rules and preferences the person set, facts that were hard to find, what is still open. " +
			fmt.Sprintf("Update them when one of those changes, not every turn. Plain Markdown, at most %d characters; never secrets.", agent.MaxChatNotes),
		"inputSchema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"notes": map[string]any{"type": "string", "description": "The whole new notes."},
		}},
	}
}

func (s *Server) chatState(ctx context.Context, me agent.Thread, raw []byte) (string, error) {
	var a struct {
		Notes *string `json:"notes"`
	}
	if err := strictArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Notes != nil && strings.TrimSpace(*a.Notes) == "" {
		return "", errors.New("the notes are empty; leave notes out to read the state")
	}
	sb, ok := s.B.(StateBackend)
	if !ok {
		return "", errUnknownTool
	}
	return sb.ChatState(ctx, me, a.Notes)
}
