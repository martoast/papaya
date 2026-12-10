// Package conductor is the hub's side of the Conductor: the one chat per
// person that runs the others (henry briefs/papaya-conductor.md).
//
// The overview is a compact, deterministic picture of everything the person
// runs: one line per chat and per terminal tab, the machines they are on,
// and what waits on the person. No model writes it: every line comes from
// state the hub already holds (status, title, the last answer's first
// sentence, a pending question, a failure). A version number goes up
// whenever a line changes, so a caller that saw version v can ask for only
// what changed since (Diff): the Conductor and the voice call keep their
// context small by asking for differences, not the whole picture again.
//
// Versions live in memory. After a hub restart they start again at 1, and a
// Diff from a version the board no longer knows answers the whole overview.
package conductor

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Chat is what the overview needs to know about one chat.
type Chat struct {
	ID       string
	Name     string
	Machine  string
	Provider string // claude | codex | gemini
	Model    string
	// State: working | needs-you | idle | failed | limited.
	State string
	// Since is when the current run started (working), in unix ms; 0: unknown.
	Since int64
	Title string
	// LastAnswer is the last assistant text (only its first sentence shows).
	LastAnswer string
	// Question is what waits on the person (needs-you): an approval or a
	// question, in words.
	Question string
	// Failure is why the chat failed (failed, limited), in words.
	Failure string
	// Self marks the Conductor itself.
	Self bool
	// Background is how many tasks the agent left running in the
	// background (subagents, watchers, commands).
	Background int
	// Offline: the chat's machine does not answer.
	Offline bool
	// Goal is what the chat works toward while that goal is active (its
	// goal, agent.Goal); GoalState is its state whatever it is, GoalDone how
	// to tell it is met, GoalSetAt when it began (ms) and GoalBudgetMin the
	// minutes it may take (0: no budget).
	Goal          string
	GoalText      string
	GoalState     string
	GoalDone      string
	GoalSetAt     int64
	GoalBudgetMin int
	GoalRev       int64 // the goal's revision (agent.Goal.Rev)
	GoalSince     int64 // when this revision began (ms)
	// GoalBudgetNoticed is the revision whose over-budget notice was given.
	GoalBudgetNoticed int64
	// Task is what the chat's running turn was asked (its message's start).
	Task string
	// Jobs says what it left running in the background, in a few words
	// ("2 subagents, oldest 12m: run tier G").
	Jobs string
	// LastStepAt is when something new last happened in it (unix ms; 0:
	// unknown); Repeating: it keeps re-running a step with no recorded file
	// change (the watcher's repetition check).
	LastStepAt int64
	Repeating  bool
	// Seq is the chat's last event number: it moves whenever anything new
	// happens in the chat (the watcher's "nothing new for a while").
	Seq int64
}

// Tab is what the overview needs to know about one terminal tab.
type Tab struct {
	Name    string
	Machine string
	// State is the agent's own status when it reports one (papaya-status:
	// working, done, needs-you), else the tab's connection state.
	State   string
	Message string // the agent's status message, if any
}

// Snapshot is everything the person runs, as the hub sees it now.
type Snapshot struct {
	Chats []Chat
	Tabs  []Tab
	// Machines are the machines chat may run on, by display name.
	Machines []string
}

// Source reads the person's snapshot.
type Source interface {
	Snapshot(ctx context.Context, owner string) (Snapshot, error)
}

// SourceFunc adapts a function to Source.
type SourceFunc func(ctx context.Context, owner string) (Snapshot, error)

// Snapshot implements Source.
func (f SourceFunc) Snapshot(ctx context.Context, owner string) (Snapshot, error) {
	return f(ctx, owner)
}

// keep is how many versions per person a Diff can start from.
const keep = 64

// Board computes overviews and their differences, per person.
type Board struct {
	src Source
	now func() time.Time
	loc *time.Location

	mu     sync.Mutex
	owners map[string]*history
}

type history struct {
	version int64
	// versions holds the line sets of the last versions, oldest first.
	versions []version
}

type version struct {
	n     int64
	lines map[string]string // key -> line
}

// New makes a board over src. now and loc may be nil (time.Now, time.Local).
func New(src Source, now func() time.Time, loc *time.Location) *Board {
	if now == nil {
		now = time.Now
	}
	if loc == nil {
		loc = time.Local
	}
	return &Board{src: src, now: now, loc: loc, owners: map[string]*history{}}
}

// Overview is the whole picture for owner and its version.
func (b *Board) Overview(ctx context.Context, owner string) (text string, ver int64) {
	snap, err := b.src.Snapshot(ctx, owner)
	if err != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		return "Papaya overview is unavailable right now: " + err.Error(), b.hist(owner).version
	}
	lines := b.lines(snap)
	ver = b.record(owner, lines)
	return b.render(snap, lines, ver), ver
}

// Diff is what changed for owner since version since, and the current
// version. A version the board does not know (too old, from before a
// restart, or 0) answers the whole overview.
func (b *Board) Diff(ctx context.Context, owner string, since int64) (text string, ver int64) {
	snap, err := b.src.Snapshot(ctx, owner)
	if err != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		return "Papaya overview is unavailable right now: " + err.Error(), b.hist(owner).version
	}
	lines := b.lines(snap)
	ver = b.record(owner, lines)
	b.mu.Lock()
	var old map[string]string
	for _, v := range b.hist(owner).versions {
		if v.n == since {
			old = v.lines
		}
	}
	b.mu.Unlock()
	if old == nil || since <= 0 {
		head := ""
		if since > 0 {
			head = fmt.Sprintf("(Version %d is too old to compare; here is everything.)\n", since)
		}
		return head + b.render(snap, lines, ver), ver
	}
	if since == ver {
		return fmt.Sprintf("No changes since version %d.", since), ver
	}
	var out []string
	for _, k := range sortedKeys(lines) {
		switch prev, ok := old[k]; {
		case !ok:
			out = append(out, "+ "+lines[k])
		case prev != lines[k]:
			out = append(out, "~ "+lines[k])
		}
	}
	for _, k := range sortedKeys(old) {
		if _, ok := lines[k]; !ok {
			out = append(out, "- "+gone(k, old[k]))
		}
	}
	return fmt.Sprintf("Changes since version %d (now %d):\n%s", since, ver, strings.Join(out, "\n")), ver
}

func (b *Board) hist(owner string) *history {
	h := b.owners[owner]
	if h == nil {
		h = &history{}
		b.owners[owner] = h
	}
	return h
}

// record stores lines as owner's newest version if they differ from the
// last one, and returns the current version.
func (b *Board) record(owner string, lines map[string]string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hist(owner)
	if n := len(h.versions); n > 0 && sameLines(h.versions[n-1].lines, lines) {
		return h.version
	}
	h.version++
	h.versions = append(h.versions, version{n: h.version, lines: lines})
	if len(h.versions) > keep {
		h.versions = h.versions[len(h.versions)-keep:]
	}
	return h.version
}

// lines are the snapshot's lines by key: "1chat:<id>", "2tab:<name>",
// "0machines" (the prefix orders the kinds).
func (b *Board) lines(s Snapshot) map[string]string {
	out := map[string]string{}
	for _, c := range s.Chats {
		out["1chat:"+c.ID] = b.chatLine(c)
	}
	for _, t := range s.Tabs {
		out["2tab:"+strings.ToLower(t.Machine+"/"+t.Name)] = tabLine(t)
	}
	if m := machinesLine(s); m != "" {
		out["0machines"] = m
	}
	return out
}

func (b *Board) chatLine(c Chat) string {
	var who []string
	if c.Machine != "" {
		who = append(who, "on "+c.Machine)
	}
	if p := strings.TrimSpace(c.Provider + " " + c.Model); p != "" {
		who = append(who, p)
	}
	name := c.Name
	if c.Self {
		name += " (you)"
	}
	line := fmt.Sprintf("chat %q (%s): ", name, strings.Join(who, ", "))
	switch c.State {
	case "working":
		line += "working"
		if c.Since > 0 {
			line += " since " + time.UnixMilli(c.Since).In(b.loc).Format("15:04")
		}
		if t := clip(c.Title, 60); t != "" {
			line += " on " + t
		}
		if t := clip(c.Task, 100); t != "" {
			line += "; task: " + t
		}
	case "needs-you":
		line += "NEEDS YOU"
		if q := clip(c.Question, 140); q != "" {
			line += ": " + q
		}
	case "failed", "limited":
		line += c.State
		if f := clip(c.Failure, 140); f != "" {
			line += ": " + f
		}
	default:
		line += c.State
		if c.Background > 0 {
			line += fmt.Sprintf(", %d background task(s) running", c.Background)
		}
		if t := clip(c.Title, 60); t != "" {
			line += " (" + t + ")"
		}
		if a := firstSentence(c.LastAnswer, 140); a != "" {
			line += "; last said: " + a
		}
	}
	if j := clip(c.Jobs, 120); j != "" {
		line += "; background: " + j
	}
	switch {
	case c.Repeating:
		line += "; REPEATING a step with no recorded file change"
	case c.LastStepAt > 0 && (c.State == "working" || c.Background > 0):
		line += "; last new step " + ago(b.now().Sub(time.UnixMilli(c.LastStepAt)))
	}
	if c.Offline {
		line += "; its machine is OFFLINE"
	}
	if g := clip(c.GoalText, 100); g != "" {
		line += "; goal"
		if c.GoalState != "" && c.GoalState != "active" {
			line += " " + strings.ToUpper(c.GoalState)
		}
		line += fmt.Sprintf(" (rev %d): %s", c.GoalRev, g)
		if d := clip(c.GoalDone, 100); d != "" {
			line += "; done when: " + d
		}
	}
	return line
}

func tabLine(t Tab) string {
	line := fmt.Sprintf("tab %q (on %s): %s", t.Name, t.Machine, cmpOr(t.State, "unknown"))
	if m := clip(t.Message, 140); m != "" {
		line += ": " + m
	}
	return line
}

func machinesLine(s Snapshot) string {
	count := map[string]int{}
	for _, c := range s.Chats {
		count[c.Machine]++
	}
	for _, t := range s.Tabs {
		count[t.Machine]++
	}
	for _, m := range s.Machines {
		if _, ok := count[m]; !ok {
			count[m] = 0
		}
	}
	delete(count, "")
	if len(count) == 0 {
		return ""
	}
	var parts []string
	for _, m := range sortedKeysInt(count) {
		parts = append(parts, fmt.Sprintf("%s (%d)", m, count[m]))
	}
	return "machines: " + strings.Join(parts, ", ")
}

// render is the whole overview: the machines, what needs the person, then
// every chat and tab.
func (b *Board) render(s Snapshot, lines map[string]string, ver int64) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Papaya overview, version %d (%s)\n", ver, b.now().In(b.loc).Format("15:04"))
	if m := lines["0machines"]; m != "" {
		sb.WriteString(m + "\n")
	}
	var waiting []string
	for _, c := range s.Chats {
		if c.State == "needs-you" {
			waiting = append(waiting, c.Name)
		}
	}
	for _, t := range s.Tabs {
		if t.State == "needs-you" {
			waiting = append(waiting, t.Name)
		}
	}
	sort.Strings(waiting)
	if len(waiting) > 0 {
		fmt.Fprintf(&sb, "waiting on the person: %s\n", strings.Join(waiting, ", "))
	}
	for _, k := range sortedKeys(lines) {
		if k == "0machines" {
			continue
		}
		sb.WriteString("- " + lines[k] + "\n")
	}
	if len(s.Chats) == 0 && len(s.Tabs) == 0 {
		sb.WriteString("(no chats or tabs)\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

// gone names a line's subject once it has disappeared.
func gone(key, line string) string {
	if key == "0machines" {
		return "machines line removed"
	}
	subject, _, _ := strings.Cut(line, ": ")
	return subject + ": gone (deleted, archived or closed)"
}

func sameLines(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeysInt(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cmpOr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// clip is s on one line, without control or format characters, at most n
// runes (an ellipsis marks a cut).
func clip(s string, n int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > n {
		r := []rune(out)
		out = strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return out
}

// firstSentence is the first sentence of text (markdown marks dropped), at
// most n runes.
func firstSentence(text string, n int) string {
	t := strings.NewReplacer("**", "", "`", "", "#", "", "> ", "").Replace(text)
	t = clip(t, 4*n)
	for i, r := range t {
		if (r == '.' || r == '!' || r == '?') && (i+1 == len(t) || t[i+1] == ' ') {
			t = t[:i+1]
			break
		}
	}
	return clip(t, n)
}

// ago is a duration in words, for "last new step 3m ago".
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%02dm ago", int(d.Hours()), int(d.Minutes())%60)
}
