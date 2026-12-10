package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
)

// Repeated work (Alex, 2026-12-09): Colibri spent hours re-running tests
// that already passed, and "running tests" looked like being on course. Busy
// is not progressing: the watcher reads a working chat's recent steps and
// flags the same command (or tool call) run again and again with no change
// to any file in between, and every progress review shows what each chat
// has actually been doing.

// Thresholds (variables for tests).
var (
	watchRepeatTimes = 3               // the same step this many times since the last edit
	watchRepeatLook  = 5 * time.Minute // how often one chat's steps are read
	workItems        = 300             // how far back the steps are read
)

// workSummary is what a chat did lately, from its stored steps.
type workSummary struct {
	// Repeats are the steps finished more than once since the last file
	// change, most first.
	Repeats []repeatedStep
	// Edits is how many file changes the window holds; Steps how many
	// finished commands and tool calls; LastEdit the newest change's id.
	Edits, Steps int
	LastEdit     string
}

// repeatedStep names a step by its kind (a command, or a tool by its name),
// never by its input or description, which may hold secrets and go in
// reports and phone notifications (Sol, goals-d206828, goals-dbfbf9e).
type repeatedStep struct {
	Label  string
	key    string // a hash of the whole input (kept to tell steps apart)
	Times  int
	Passed int // how many of them succeeded (a command's exit 0)
}

// recentWork reads a chat's recent steps.
func (c *Chat) recentWork(ctx context.Context, threadID string) (workSummary, bool) {
	snap, err := c.opts.Store.Snapshot(ctx, threadID, workItems)
	if err != nil {
		return workSummary{}, false
	}
	var ws workSummary
	since := map[string]*repeatedStep{} // since the last file change
	var order []string
	for _, it := range snap.Items {
		switch it.Type {
		case agent.ItemFileChange:
			ws.Edits++
			ws.LastEdit = it.ID
			since, order = map[string]*repeatedStep{}, nil
		case agent.ItemCommand, agent.ItemTool:
			key, label, ok, done := stepOf(it)
			if key == "" || !done {
				continue // only finished attempts count
			}
			ws.Steps++
			if readOnlyStep(it) {
				// Reading (a review's git show and grep) changes no file by
				// design: running it again is not drifting (the Conductor,
				// 2026-12-10, after Sol's reviews were flagged).
				continue
			}
			r := since[key]
			if r == nil {
				r = &repeatedStep{Label: label, key: key}
				since[key] = r
				order = append(order, key)
			}
			r.Times++
			if ok {
				r.Passed++
			}
		}
	}
	for _, k := range order {
		if r := since[k]; r.Times > 1 {
			ws.Repeats = append(ws.Repeats, *r)
		}
	}
	sort.SliceStable(ws.Repeats, func(i, j int) bool { return ws.Repeats[i].Times > ws.Repeats[j].Times })
	return ws, true
}

// stepOf is a step's key (a hash of its whole input), its label, whether it
// succeeded and whether it finished.
func stepOf(it agent.Item) (key, label string, ok, done bool) {
	done = it.Status == agent.ItemCompleted || it.Status == agent.ItemFailed
	h := fnv.New64a()
	switch it.Type {
	case agent.ItemCommand:
		var cm agent.Command
		if json.Unmarshal(it.Payload, &cm) != nil || strings.TrimSpace(cm.Input) == "" {
			return "", "", false, false
		}
		h.Write([]byte("cmd\x00" + cm.Input))
		// Not its input, nor its description (the agent writes that, and it
		// can quote a secret too): only that it is a command (Sol,
		// goals-dbfbf9e). The Conductor reads the chat for which.
		label = "the same command"
		return fmt.Sprintf("%x", h.Sum64()), label, it.Status == agent.ItemCompleted && (cm.ExitCode == nil || *cm.ExitCode == 0), done
	case agent.ItemTool:
		var tl agent.Tool
		if json.Unmarshal(it.Payload, &tl) != nil || tl.Name == "" {
			return "", "", false, false
		}
		h.Write([]byte("tool\x00" + tl.Server + "\x00" + tl.Name + "\x00" + string(tl.Input)))
		return fmt.Sprintf("%x", h.Sum64()), "the tool " + oneLine(tl.Name, 60), it.Status == agent.ItemCompleted, done
	}
	return "", "", false, false
}

// words says what a chat did lately, in one line, for a progress review.
func (ws workSummary) words() string {
	if ws.Steps == 0 {
		return ""
	}
	out := fmt.Sprintf("%d finished step(s) and %d file change(s) lately", ws.Steps, ws.Edits)
	var rep []string
	for i, r := range ws.Repeats {
		if i == 3 {
			break
		}
		rep = append(rep, fmt.Sprintf("%q %d× (%d passed)", r.Label, r.Times, r.Passed))
	}
	if len(rep) > 0 {
		out += "; repeated since the last change: " + strings.Join(rep, ", ")
	}
	return out
}

// repeatSignal reads a working chat's steps (at most every watchRepeatLook)
// and reports the step it keeps re-running with nothing changed in between,
// once per step and per latest file change.
func (c *Chat) repeatSignal(ctx context.Context, ch conductor.Chat, now time.Time) (watchSignal, bool) {
	if ch.Self || (ch.State != "working" && ch.Background == 0) {
		return watchSignal{}, false
	}
	c.sentry.mu.Lock()
	cw := c.sentry.chats[ch.ID]
	if cw == nil || now.Sub(cw.repeatAt) < watchRepeatLook {
		c.sentry.mu.Unlock()
		return watchSignal{}, false
	}
	cw.repeatAt = now
	c.sentry.mu.Unlock()
	ws, ok := c.recentWork(ctx, ch.ID)
	repeating := ok && len(ws.Repeats) > 0 && ws.Repeats[0].Times >= watchRepeatTimes
	c.sentry.mu.Lock()
	cw.repeating = repeating // what the overview shows, as of this read
	c.sentry.mu.Unlock()
	if !repeating {
		return watchSignal{}, false
	}
	top := ws.Repeats[0]
	// One report until a new file change is seen, whichever step leads
	// and whatever leaves the window (Sol, goals-dbfbf9e): an edit that
	// aged out of the window is not a new one.
	c.sentry.mu.Lock()
	newEdit := ws.LastEdit != "" && ws.LastEdit != cw.repeatEdit
	if cw.repeatSent && !newEdit {
		c.sentry.mu.Unlock()
		return watchSignal{}, false
	}
	cw.repeatSent = true
	if ws.LastEdit != "" {
		cw.repeatEdit = ws.LastEdit
	}
	c.sentry.mu.Unlock()
	since := "since its last file change"
	if ws.Edits == 0 {
		since = "with no recorded file change"
	}
	detail := fmt.Sprintf("%q %d times %s, %d of them passed", top.Label, top.Times, since, top.Passed)
	return withGoal(watchSignal{ChatID: ch.ID, Name: ch.Name, Machine: ch.Machine, Kind: sigRepeat, Detail: detail, Self: ch.Self}, ch), true
}

// readOnlyStep reports whether a finished step is a shell command that only
// reads: every part of it (split on && || ; |) a known reading command
// (git show, diff, log, status...; grep, rg, cat, sed -n, ls...), with no
// redirection to a file and no in-place edit. Anything not recognised
// counts, so a doubtful command is still watched.
func readOnlyStep(it agent.Item) bool {
	if it.Type != agent.ItemCommand {
		return false
	}
	var cm agent.Command
	if json.Unmarshal(it.Payload, &cm) != nil {
		return false
	}
	return readOnlyCommand(cm.Input)
}

// readOnlyGit are the git subcommands that only read.
var readOnlyGit = map[string]bool{"show": true, "diff": true, "log": true, "status": true, "blame": true, "ls-files": true,
	"rev-parse": true, "grep": true, "cat-file": true, "shortlog": true, "describe": true, "merge-base": true, "rev-list": true, "ls-tree": true}

// readOnlyTools are the commands that only read (given no redirection and,
// for sed, no -i).
var readOnlyTools = map[string]bool{"grep": true, "rg": true, "cat": true, "head": true, "tail": true, "sed": true, "ls": true,
	"wc": true, "nl": true, "file": true, "stat": true, "tree": true, "jq": true, "echo": true, "pwd": true, "which": true,
	"cut": true, "sort": true, "uniq": true, "diff": true, "find": true, "awk": true, "less": true, "true": true, "cd": true}

func readOnlyCommand(in string) bool {
	in = strings.TrimSpace(in)
	// A shell wrapper (Codex runs commands as bash -lc '...').
	for _, w := range []string{"bash -lc ", "bash -c ", "sh -c ", "/bin/bash -lc ", "/bin/bash -c ", "/bin/sh -c ", "zsh -lc ", "zsh -c "} {
		if strings.HasPrefix(in, w) {
			in = strings.Trim(strings.TrimSpace(strings.TrimPrefix(in, w)), `'"`)
			break
		}
	}
	if in == "" || strings.ContainsAny(in, ">`") || strings.Contains(in, "$(") {
		return false // a redirection to a file, or a command inside one: not plainly reading
	}
	parts := strings.FieldsFunc(strings.NewReplacer("&&", ";", "||", ";", "|", ";", "\n", ";").Replace(in), func(r rune) bool { return r == ';' || r == '\n' })
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		f := strings.Fields(p)
		if len(f) == 0 {
			continue
		}
		// Leading VAR=value assignments.
		for len(f) > 0 && strings.Contains(f[0], "=") && !strings.HasPrefix(f[0], "-") {
			f = f[1:]
		}
		if len(f) == 0 {
			return false
		}
		switch cmd := f[0]; {
		case cmd == "git":
			sub := ""
			for i := 1; i < len(f); i++ {
				a := f[i]
				if a == "-C" || a == "-c" {
					i++ // git -C dir, git -c key=value
					continue
				}
				if strings.HasPrefix(a, "-") {
					continue // --no-pager
				}
				sub = a
				break
			}
			if !readOnlyGit[sub] {
				return false
			}
		case cmd == "sed":
			for _, a := range f[1:] {
				if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" {
					return false
				}
			}
		case cmd == "find":
			for _, a := range f[1:] {
				if a == "-delete" || a == "-exec" || a == "-execdir" || a == "-ok" {
					return false
				}
			}
		case readOnlyTools[cmd]:
		default:
			return false
		}
	}
	return true
}
