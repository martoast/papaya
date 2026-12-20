package peers

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// share_file: the agent shows the person a picture, video or audio file it
// made (proof of work: a screenshot, a screen recording; a voice note), in
// its own chat. The hub fetches the file from the agent's machine, checks it
// is a PNG, JPEG, GIF, MP4 or audio file (OGG, MP3, WAV, M4A) of at most 50 MB, keeps it and adds it to the chat. The agent's
// CLI is papaya-share (papaya-runner share), which calls this tool.

// ShareResult is what share_file answers.
type ShareResult struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // image | video | audio | file
	Size int64  `json:"size"`
}

func shareTool() map[string]any {
	return map[string]any{"name": "share_file", "_meta": map[string]any{"anthropic/alwaysLoad": true},
		"description": "Give the person a file in this chat: a picture, video or audio file you made (a screenshot, a screen recording, a voice note or sample) shows and plays there; any other file (a PDF, a spreadsheet, a document, a zip, a CSV) arrives as a download card they can open or save. At most 50 MB. When the person asks you to get them a file (\"get me that PDF\"), download it to your machine and share it with this tool. For audio the person may play on an iPhone prefer MP3 or M4A (Safari may not play OGG). Use it at the end of a task as proof of what you did. The same as running `papaya-share <file> [caption]`.",
		"inputSchema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"path"},
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "Absolute path of the file on your machine."},
				"caption": map[string]any{"type": "string", "description": "Optional: one line saying what it shows."},
			}},
	}
}

func (s *Server) share(ctx context.Context, me agent.Thread, raw []byte) (string, error) {
	var a struct {
		Path    string `json:"path"`
		Caption string `json:"caption"`
	}
	if err := strictArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Path == "" || !strings.HasPrefix(a.Path, "/") || path.Clean(a.Path) != a.Path {
		return "", errors.New("path must be an absolute, clean path of a file on your machine")
	}
	if r := []rune(strings.TrimSpace(a.Caption)); len(r) > agent.MaxCaptionRunes {
		return "", errors.New("caption is too long (at most 500 characters)")
	}
	r, err := s.B.Share(ctx, me, a.Path, strings.TrimSpace(a.Caption))
	if err != nil {
		return "", err
	}
	return jsonText(r)
}
