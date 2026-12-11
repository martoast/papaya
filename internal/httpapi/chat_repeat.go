package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"regexp"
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
	switch it.Type {
	case agent.ItemTool:
		// Waiting on another agent, or looking at one, is not doing the
		// same work again (the Conductor, 2026-12-10: wait_for_agent while a
		// review or CI runs was flagged every few minutes).
		var tl agent.Tool
		if json.Unmarshal(it.Payload, &tl) != nil {
			return false
		}
		return papayaWaitTool(tl)
	case agent.ItemCommand:
		var cm agent.Command
		if json.Unmarshal(it.Payload, &cm) != nil {
			return false
		}
		return readOnlyCommand(cm.Input) || waitCommand(cm.Input)
	}
	return false
}

// shellWrappers are the -c wrappers runners record commands in.
var shellWrappers = []string{"bash -lc ", "bash -c ", "sh -c ", "/bin/bash -lc ", "/bin/bash -c ", "/bin/sh -c ",
	"/usr/bin/bash -lc ", "/usr/bin/bash -c ", "zsh -lc ", "zsh -c ", "/bin/zsh -lc ", "/bin/zsh -c "}

// unwrapShell is in without a -c wrapper (its one script word, unquoted);
// ok is false when a wrapper holds anything but exactly one word.
func unwrapShell(in string) (string, bool) {
	in = strings.TrimSpace(in)
	for _, w := range shellWrappers {
		if strings.HasPrefix(in, w) {
			words, ok := shellParts(strings.TrimPrefix(in, w))
			if !ok || len(words) != 1 || len(words[0]) != 1 {
				return "", false // the wrapper takes exactly one word: the script
			}
			return words[0][0], true
		}
	}
	return in, true
}

// waitingTools are Papaya's tools that wait for, or look at, other agents.
var waitingTools = map[string]bool{"wait_for_agent": true, "read_agent": true, "list_agents": true}

// papayaWaitTool reports whether tl is one of Papaya's own waiting tools:
// named mcp__papaya__<tool>, or <tool> from the server "papaya". The same
// name from any other server counts as work.
func papayaWaitTool(tl agent.Tool) bool {
	if rest, ok := strings.CutPrefix(tl.Name, "mcp__papaya__"); ok {
		return waitingTools[rest] && (tl.Server == "" || tl.Server == "papaya")
	}
	return tl.Server == "papaya" && waitingTools[tl.Name]
}

var (
	sleepRE    = regexp.MustCompile(`^sleep [0-9]+(\.[0-9]+)?[smh]?$`)
	waitLoopRE = regexp.MustCompile(`^(until|while) (.+?); ?do sleep [0-9]+(\.[0-9]+)?[smh]?; ?done$`)
	ghWatchRE  = regexp.MustCompile(`^gh (run watch|pr checks)( |$)`)
)

// waitCommand reports whether a command only waits: a bare sleep, gh's own
// watchers (gh run watch, gh pr checks --watch), or a loop that sleeps until
// a reading command says so (until grep -q DONE f; do sleep 60; done). Its
// parts are checked like a reading command's; anything else counts.
func waitCommand(in string) bool {
	in = strings.TrimSpace(in)
	in, ok := unwrapShell(in)
	if !ok {
		return false
	}
	in = strings.TrimSpace(in)
	switch {
	case sleepRE.MatchString(in):
		return true
	case ghWatchRE.MatchString(in):
		parts, ok := shellParts(in)
		if !ok || len(parts) != 1 {
			return false // the watcher alone, nothing after it
		}
		if parts[0][1] == "pr" {
			// gh pr checks waits only with its own --watch option (not a
			// value that happens to hold the text; none after --).
			for _, a := range parts[0][3:] {
				if a == "--" {
					return false
				}
				if a == "--watch" || strings.HasPrefix(a, "--watch=") {
					return true
				}
			}
			return false
		}
		return true
	}
	m := waitLoopRE.FindStringSubmatch(in)
	if m == nil {
		return false
	}
	cond := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m[2]), "! "))
	return readOnlyCommand(cond)
}

// readOnlyGit are the git subcommands that only read.
var readOnlyGit = map[string]bool{"show": true, "diff": true, "log": true, "status": true, "blame": true, "ls-files": true,
	"rev-parse": true, "grep": true, "cat-file": true, "shortlog": true, "describe": true, "merge-base": true, "rev-list": true, "ls-tree": true}

// readers are the commands that only read with any of their common options,
// except those listed against them (which write a file or run a helper).
var readers = map[string][]string{
	"grep": nil, "cat": nil, "head": nil, "tail": nil, "ls": nil, "wc": nil, "nl": nil, "stat": nil, "jq": nil,
	"echo": nil, "pwd": nil, "which": nil, "cut": nil, "diff": nil, "true": nil, "cd": nil,
	"rg":   {"--pre", "--pre-glob", "-z", "--search-zip"},
	"sort": {"-o", "--output", "--compress-program"},
	"tree": {"-o"},
	"find": {"-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"},
	"git":  {"--output", "--ext-diff", "--textconv", "-o"},
}

var (
	assignRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	sedPrintRE = regexp.MustCompile(`^[0-9$]+(,[0-9$]+)?p$`)
)

// readOnlyCommand reports whether a shell command only reads. It parses a
// small subset of shell (a -c wrapper; words with '...', "..." and \
// escapes, unquoted as the shell would; parts joined by && || ; | or new
// lines; leading NAME=value assignments) and refuses anything else (a lone
// &, redirection, substitution even inside "...", subshells, grouping);
// in it only the common reading forms of known commands pass, checked on
// the unquoted words, so quoting an option cannot hide it. Anything
// unrecognised counts.
func readOnlyCommand(in string) bool {
	in = strings.TrimSpace(in)
	in, ok := unwrapShell(in)
	if !ok {
		return false
	}
	parts, ok := shellParts(in)
	if !ok {
		return false
	}
	n := 0
	for _, f := range parts {
		for len(f) > 0 && assignRE.MatchString(f[0]) {
			f = f[1:]
		}
		if len(f) == 0 {
			return false // only assignments
		}
		if !readerPart(f) {
			return false
		}
		n++
	}
	return n > 0 // at least one command
}

// shellParts splits s into simple commands (each its unquoted words) on
// && || ; | and new lines outside quotes. ok is false for what the subset
// does not cover: an unclosed quote, a lone &, > < ( ) { } * ? [ or a
// backtick unquoted, $ outside single quotes (unless escaped), an empty
// part. A backslash-newline is removed, as the shell removes it.
func shellParts(s string) (parts [][]string, ok bool) {
	var words []string
	var cur strings.Builder
	inWord, quote := false, byte(0)
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endPart := func() bool {
		endWord()
		if len(words) == 0 {
			return false
		}
		parts = append(parts, words)
		words = nil
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case quote == '"':
			switch {
			case c == '"':
				quote = 0
			case c == '`' || c == '$':
				return nil, false // substitution or expansion runs even inside "..."
			case c == '\\' && i+1 < len(s) && s[i+1] == '\n':
				i++ // a line continuation: removed, as the shell does
			case c == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0:
				i++
				cur.WriteByte(s[i])
			default:
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			i++
			if s[i] == '\n' {
				continue // a line continuation: removed, as the shell does
			}
			cur.WriteByte(s[i])
			inWord = true
		case c == ' ' || c == '\t':
			endWord()
		case c == '\n' || c == ';':
			if !endPart() {
				return nil, false
			}
		case c == '|' || c == '&':
			if i+1 < len(s) && s[i+1] == c {
				i++ // && or ||
			} else if c == '&' {
				return nil, false // a lone &: in the background
			}
			if !endPart() {
				return nil, false
			}
		case strings.IndexByte("><(){}`$*?[", c) >= 0:
			// Redirection, subshell, grouping, substitution, parameter
			// expansion, or an unquoted glob: the word the command gets is
			// not the word written here.
			return nil, false
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	endWord()
	if len(words) > 0 {
		parts = append(parts, words)
	}
	return parts, len(parts) > 0
}

// readerPart reports whether one simple command (its words) only reads.
func readerPart(f []string) bool {
	cmd, args := f[0], f[1:]
	if cmd == "sed" {
		// Only the printed-range form: sed -n 'N,Mp' files.
		if len(args) < 2 || args[0] != "-n" || !sedPrintRE.MatchString(args[1]) {
			return false
		}
		for _, a := range args[2:] {
			if strings.HasPrefix(a, "-") {
				return false
			}
		}
		return true
	}
	if cmd == "uniq" {
		// uniq IN OUT writes OUT: at most one file.
		files := 0
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				files++
			}
		}
		return files <= 1
	}
	refused, ok := readers[cmd]
	if !ok {
		return false
	}
	for _, a := range args {
		for _, r := range refused {
			if a == r || strings.HasPrefix(a, r+"=") || (len(r) == 2 && r[0] == '-' && r[1] != '-' && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], r[1:])) {
				return false // also a clustered short option (sort -uo out)
			}
		}
	}
	if cmd == "git" {
		sub := ""
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "-C" || a == "-c" {
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			sub = a
			break
		}
		return readOnlyGit[sub]
	}
	return true
}
