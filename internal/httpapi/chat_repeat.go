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
