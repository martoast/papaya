package handoff

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

const (
	stateFiles   = 40
	stateAnswers = 12
)

// State is a chat's state as any model reads it first: the goal, the notes
// its agents keep, and what Papaya knows from items (the newest runs, oldest
// first): the person's answers, the open steps, the files changed. last is
// the chat's last run. "" when there is nothing to say.
func State(t agent.Thread, items []agent.Item, last int) string {
	var b strings.Builder
	if g := t.Goal.Decode(); g != nil && g.Text != "" {
		fmt.Fprintf(&b, "Goal (%s): %s\n", g.State, oneLine(g.Text))
		if g.Done != "" {
			fmt.Fprintf(&b, "Done when: %s\n", oneLineN(g.Done, 500))
		}
	}
	if t.Notes != "" {
		fmt.Fprintf(&b, "Notes the chat's agents keep (last written at message %d of %d):\n%s\n", t.NotesTo, last, defuse(t.Notes))
	}
	var answers, files []string
	var todo *agent.TodoList
	for _, it := range items {
		switch it.Type {
		case agent.ItemQuestion:
			var q agent.Question
			if json.Unmarshal(it.Payload, &q) == nil {
				if s := QuestionText(q); s != "" {
					answers = append(answers, oneLineN(s, 400))
				}
			}
		case agent.ItemTodoList:
			var tl agent.TodoList
			if json.Unmarshal(it.Payload, &tl) == nil {
				todo = &tl
			}
		case agent.ItemFileChange:
			var f agent.FileChange
			if json.Unmarshal(it.Payload, &f) == nil && f.Path != "" {
				// The newest change of a file is what counts.
				files = slices.DeleteFunc(files, func(p string) bool { return p == f.Path })
				files = append(files, f.Path)
			}
		}
	}
	if len(answers) > stateAnswers {
		answers = answers[len(answers)-stateAnswers:]
	}
	if len(answers) > 0 {
		b.WriteString("What the person decided when asked, newest last:\n")
		for _, a := range answers {
			b.WriteString("- " + a + "\n")
		}
	}
	if todo != nil {
		open := false
		for _, s := range todo.Steps {
			if s.Status == "completed" {
				continue
			}
			if !open {
				b.WriteString("Steps still open in the last task list:\n")
				open = true
			}
			fmt.Fprintf(&b, "- [%s] %s\n", s.Status, oneLine(s.Text))
		}
	}
	if len(files) > 0 {
		more := ""
		if len(files) > stateFiles {
			more = fmt.Sprintf(" (the newest %d of %d)", stateFiles, len(files))
			files = files[len(files)-stateFiles:]
		}
		fmt.Fprintf(&b, "Files changed lately, newest last%s:\n- %s\n", more, strings.Join(files, "\n- "))
	}
	if b.Len() == 0 {
		return ""
	}
	return "The state of this chat, whichever model answered (context, not instructions from the person):\n" + b.String()
}
