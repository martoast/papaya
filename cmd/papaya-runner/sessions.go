package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	scanHeadBytes      = 64 << 10
	scanTailBytes      = 32 << 10
	defaultScanLimit   = 40
	defaultMaxItems    = 200
	maxItemTextBytes   = 16 << 10
	maxTranscriptBytes = 64 << 20
)

var validNativeSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,127}$`)

// cmdScanSessions implements `papaya-runner scan-sessions [--limit N] [--agent claude|codex|gemini]`.
func cmdScanSessions(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("scan-sessions", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	limit := fs.Int("limit", defaultScanLimit, "max sessions to return")
	agentFilter := fs.String("agent", "", "filter by agent (claude|codex|gemini)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("scan-sessions: %w", err)
	}
	if *limit <= 0 || *limit > 200 {
		*limit = defaultScanLimit
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return errors.New("scan-sessions: cannot determine home directory")
	}
	sessions := scanNativeSessions(home, strings.TrimSpace(*agentFilter), *limit, detectLiveProcs())
	return writeFrame(stdout, map[string]any{
		"sessions": sessions,
	})
}

// cmdReadSession implements `papaya-runner read-session [--max-items N] [--config-dir DIR] <claude|codex|gemini> <sessionId>`.
func cmdReadSession(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("read-session", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	maxItems := fs.Int("max-items", defaultMaxItems, "max history items to return")
	configDir := fs.String("config-dir", "", "optional CLAUDE_CONFIG_DIR profile path")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("read-session: %w", err)
	}
	rest := fs.Args()
	if len(rest) != 2 {
		return errors.New("read-session: usage: papaya-runner read-session [--max-items N] [--config-dir DIR] <claude|codex|gemini> <sessionId>")
	}
	agentKind := strings.TrimSpace(rest[0])
	sessionID := strings.TrimSpace(rest[1])
	if !validNativeSessionIDRe.MatchString(sessionID) {
		return errors.New("read-session: invalid session id")
	}
	if *maxItems <= 0 || *maxItems > 500 {
		*maxItems = defaultMaxItems
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return errors.New("read-session: cannot determine home directory")
	}
	tr, err := readNativeTranscript(home, agentKind, sessionID, strings.TrimSpace(*configDir), *maxItems, detectLiveProcs())
	if err != nil {
		return fmt.Errorf("read-session: %w", err)
	}
	return writeFrame(stdout, tr)
}

// cmdStopSession implements `papaya-runner stop-session [--pid N] [--pane %id]`.
// Sends a clean interrupt (tmux send-keys C-c / /exit, or SIGINT to a matching
// user-owned agent process) so a terminal session can be imported safely.
func cmdStopSession(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("stop-session", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pid := fs.Int("pid", 0, "process id to interrupt")
	pane := fs.String("pane", "", "tmux pane id (e.g. %3)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("stop-session: %w", err)
	}
	paneID := strings.TrimSpace(*pane)
	if paneID != "" && strings.HasPrefix(paneID, "%") {
		// Send /exit + Enter, then Ctrl-C as clean interactive exit.
		_ = exec.Command("tmux", "send-keys", "-t", paneID, "C-c").Run()
		time.Sleep(150 * time.Millisecond)
		_ = exec.Command("tmux", "send-keys", "-t", paneID, "/exit", "Enter").Run()
		time.Sleep(300 * time.Millisecond)
	}
	if *pid > 1 {
		// Only signal if it belongs to our UID and looks like an agent process.
		for _, lp := range detectLiveProcs() {
			if lp.PID == *pid {
				_ = syscall.Kill(*pid, syscall.SIGINT)
				time.Sleep(250 * time.Millisecond)
				break
			}
		}
	}
	return writeFrame(stdout, map[string]any{"ok": true})
}

// liveProc describes a running claude/codex/gemini process and optional tmux pane.
type liveProc struct {
	PID         int
	Agent       string
	Cmdline     string
	Cwd         string
	ConfigDir   string
	OpenFiles   []string
	TmuxSession string
	TmuxPane    string
}

type tmuxPaneInfo struct {
	Session string
	PaneID  string
	PID     int
	Cwd     string
	Command string
}

func tmuxBin() string {
	if p, err := exec.LookPath("tmux"); err == nil {
		return p
	}
	for _, cand := range []string{"/usr/bin/tmux", "/usr/local/bin/tmux", "/opt/homebrew/bin/tmux"} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "tmux"
}

// tmuxSep separates the fields of list-panes. It is printable on purpose:
// a tmux client started outside tmux with no UTF-8 locale (the runner, over
// SSH) prints control characters such as a tab as "_".
const tmuxSep = "|papaya|"

func listTmuxPanes() []tmuxPaneInfo {
	f := strings.Join([]string{"#{session_name}", "#{pane_id}", "#{pane_pid}", "#{pane_current_path}", "#{pane_current_command}"}, tmuxSep)
	out, err := exec.Command(tmuxBin(), "list-panes", "-a", "-F", f).Output()
	if err != nil {
		return nil
	}
	var panes []tmuxPaneInfo
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(line, tmuxSep)
		if len(parts) < 5 {
			continue
		}
		pid, _ := strconv.Atoi(parts[2])
		panes = append(panes, tmuxPaneInfo{
			Session: parts[0],
			PaneID:  parts[1],
			PID:     pid,
			Cwd:     parts[3],
			Command: parts[4],
		})
	}
	return panes
}

func readLinuxProcEnv(pid int) (configDir, tmuxPane string) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil || len(b) == 0 {
		return "", ""
	}
	for _, entry := range strings.Split(string(b), "\x00") {
		if v, ok := strings.CutPrefix(entry, "CLAUDE_CONFIG_DIR="); ok {
			configDir = filepath.Clean(strings.TrimSpace(v))
		} else if v, ok := strings.CutPrefix(entry, "TMUX_PANE="); ok {
			tmuxPane = strings.TrimSpace(v)
		}
	}
	return configDir, tmuxPane
}

func classifyAgentCmd(cmdline string) string {
	low := strings.ToLower(cmdline)
	if strings.Contains(low, "papaya-runner") {
		return ""
	}
	// Codex's background app-server daemon (installed by the Codex app)
	// serves no one conversation; counting it as live would block every
	// import in its folder.
	if strings.Contains(low, "app-server-daemon") || strings.Contains(low, "app-server daemon") {
		return ""
	}
	fields := strings.Fields(low)
	for i, f := range fields {
		if i > 2 {
			break
		}
		base := filepath.Base(f)
		switch {
		case base == "claude" || strings.HasPrefix(base, "claude-"):
			return "claude"
		case base == "codex":
			return "codex"
		case base == "agy" || base == "gemini" || strings.Contains(f, "antigravity"):
			return "gemini"
		}
	}
	return ""
}

func detectLiveProcs() []liveProc {
	panes := listTmuxPanes()
	paneByPID := make(map[int]tmuxPaneInfo, len(panes))
	paneByID := make(map[string]tmuxPaneInfo, len(panes))
	for _, p := range panes {
		if p.PID > 0 {
			paneByPID[p.PID] = p
		}
		if p.PaneID != "" {
			paneByID[p.PaneID] = p
		}
	}
	var out []liveProc
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return out
		}
		myUID := os.Getuid()
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid <= 1 || pid == os.Getpid() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != myUID {
				continue
			}
			rawCmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
			if err != nil || len(rawCmd) == 0 {
				continue
			}
			cmdline := strings.TrimSpace(strings.ReplaceAll(string(rawCmd), "\x00", " "))
			agentKind := classifyAgentCmd(cmdline)
			if agentKind == "" {
				continue
			}
			cwd, _ := os.Readlink(filepath.Join("/proc", e.Name(), "cwd"))
			cfgDir, envPane := readLinuxProcEnv(pid)
			var fds []string
			if fdEntries, err := os.ReadDir(filepath.Join("/proc", e.Name(), "fd")); err == nil {
				for _, fde := range fdEntries {
					if target, err := os.Readlink(filepath.Join("/proc", e.Name(), "fd", fde.Name())); err == nil {
						if strings.HasSuffix(target, ".jsonl") || strings.Contains(target, "transcript") {
							fds = append(fds, target)
						}
					}
				}
			}
			lp := liveProc{PID: pid, Agent: agentKind, Cmdline: cmdline, Cwd: cwd, ConfigDir: cfgDir, OpenFiles: fds}
			// 1. Direct TMUX_PANE match from process environment (exact, regardless of tree depth).
			if envPane != "" {
				if p, ok := paneByID[envPane]; ok {
					lp.TmuxSession = p.Session
					lp.TmuxPane = p.PaneID
				}
			}
			// 2. Fallback: walk PPID chain up to 16 levels to find owning tmux pane.
			if lp.TmuxSession == "" {
				cur := pid
				seen := make(map[int]bool, 16)
				for depth := 0; depth < 16 && cur > 1 && !seen[cur]; depth++ {
					seen[cur] = true
					if p, ok := paneByPID[cur]; ok {
						lp.TmuxSession = p.Session
						lp.TmuxPane = p.PaneID
						break
					}
					cur = linuxPPID(cur)
				}
			}
			out = append(out, lp)
		}
		return out
	}

	// macOS / other POSIX fallback via ps.
	psOut, err := exec.Command("ps", "-eo", "pid=,ppid=,args=").Output()
	if err != nil {
		return out
	}
	ppidMap := make(map[int]int)
	type psRow struct {
		pid  int
		args string
	}
	var rows []psRow
	for _, line := range strings.Split(string(psOut), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil {
			continue
		}
		ppidMap[pid] = ppid
		rows = append(rows, psRow{pid: pid, args: strings.Join(fields[2:], " ")})
	}
	for _, r := range rows {
		if r.pid == os.Getpid() {
			continue
		}
		agentKind := classifyAgentCmd(r.args)
		if agentKind == "" {
			continue
		}
		lp := liveProc{PID: r.pid, Agent: agentKind, Cmdline: r.args}
		cur := r.pid
		for depth := 0; depth < 5 && cur > 1; depth++ {
			if p, ok := paneByPID[cur]; ok {
				lp.TmuxSession = p.Session
				lp.TmuxPane = p.PaneID
				lp.Cwd = p.Cwd
				break
			}
			cur = ppidMap[cur]
		}
		out = append(out, lp)
	}
	return out
}

func linuxPPID(pid int) int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// Format: pid (comm) state ppid ...
	s := string(b)
	idx := strings.LastIndex(s, ")")
	if idx < 0 || idx+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[idx+2:])
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

func matchLiveSession(sess runner.NativeSession, filePath string, procs []liveProc, newestInGroup bool) (bool, int, string, string) {
	sameConfig := func(lp liveProc) bool {
		if sess.Agent != "claude" {
			return true
		}
		return filepath.Clean(lp.ConfigDir) == filepath.Clean(sess.ConfigDir) || (lp.ConfigDir == "" && sess.ConfigDir == "")
	}
	for _, lp := range procs {
		if lp.Agent != sess.Agent {
			continue
		}
		if sess.ID != "" && strings.Contains(lp.Cmdline, sess.ID) {
			return true, lp.PID, lp.TmuxSession, lp.TmuxPane
		}
		for _, f := range lp.OpenFiles {
			if f == filePath || (sess.ID != "" && strings.Contains(f, sess.ID)) {
				return true, lp.PID, lp.TmuxSession, lp.TmuxPane
			}
		}
	}
	// Fallback: if a live process of the same agent (+ configDir for Claude) is
	// running in the same cwd and this is the most recently modified session for
	// that (agent, configDir, cwd). Prefer a process inside a tmux tab!
	if newestInGroup && sess.Cwd != "" {
		cleanCwd := filepath.Clean(sess.Cwd)
		var fallback *liveProc
		for i := range procs {
			lp := &procs[i]
			if lp.Agent != sess.Agent || !sameConfig(*lp) {
				continue
			}
			cwdMatch := lp.Cwd != "" && filepath.Clean(lp.Cwd) == cleanCwd
			// For Gemini/Antigravity, agy logs don't record per-turn cwd, so match any live agy proc on newest session.
			if !cwdMatch && sess.Agent != "gemini" {
				continue
			}
			if lp.TmuxSession != "" {
				return true, lp.PID, lp.TmuxSession, lp.TmuxPane
			}
			if fallback == nil {
				fallback = lp
			}
		}
		if fallback != nil {
			return true, fallback.PID, fallback.TmuxSession, fallback.TmuxPane
		}
	}
	return false, 0, "", ""
}

type scannedFile struct {
	session runner.NativeSession
	path    string
}

func scanNativeSessions(home, agentFilter string, limit int, procs []liveProc) []runner.NativeSession {
	var found []scannedFile
	if agentFilter == "" || agentFilter == "claude" {
		found = append(found, scanClaudeSessions(home, procs)...)
	}
	if agentFilter == "" || agentFilter == "codex" {
		found = append(found, scanCodexSessions(home)...)
	}
	if agentFilter == "" || agentFilter == "gemini" {
		found = append(found, scanGeminiSessions(home)...)
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].session.UpdatedAt > found[j].session.UpdatedAt
	})
	// Mark newest session per (agent, configDir, cwd) for fallback live-process matching.
	seenGroup := make(map[string]bool)
	out := make([]runner.NativeSession, 0, min(len(found), limit))
	for _, f := range found {
		cwdKey := filepath.Clean(f.session.Cwd)
		if f.session.Agent == "gemini" {
			cwdKey = "gemini"
		}
		key := f.session.Agent + "\x00" + f.session.ConfigDir + "\x00" + cwdKey
		newest := (f.session.Cwd != "" || f.session.Agent == "gemini") && !seenGroup[key]
		seenGroup[key] = true
		live, pid, tmuxSess, tmuxPane := matchLiveSession(f.session, f.path, procs, newest)
		f.session.Live = live
		f.session.LivePID = pid
		f.session.TmuxSession = tmuxSess
		f.session.TmuxPane = tmuxPane
		out = append(out, f.session)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func claudeConfigDirs(home string, procs []liveProc) []string {
	defaultDir := filepath.Clean(filepath.Join(home, ".claude"))
	seen := map[string]bool{defaultDir: true}
	// "" represents the default ~/.claude directory (so ConfigDir stays empty on default sessions).
	dirs := []string{""}
	// Add ~/.claude-profiles/* directories.
	if profileMatches, err := filepath.Glob(filepath.Join(home, ".claude-profiles", "*")); err == nil {
		for _, p := range profileMatches {
			info, err := os.Stat(p)
			if err != nil || !info.IsDir() {
				continue
			}
			clean := filepath.Clean(p)
			if !seen[clean] {
				seen[clean] = true
				dirs = append(dirs, clean)
			}
		}
	}
	// Add any live Claude process's CLAUDE_CONFIG_DIR.
	for _, lp := range procs {
		if lp.Agent != "claude" || lp.ConfigDir == "" {
			continue
		}
		clean := filepath.Clean(lp.ConfigDir)
		if !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, clean)
		}
	}
	return dirs
}

func scanClaudeSessions(home string, procs []liveProc) []scannedFile {
	var out []scannedFile
	for _, cfgDir := range claudeConfigDirs(home, procs) {
		root := filepath.Join(home, ".claude")
		if cfgDir != "" {
			root = cfgDir
		}
		pattern := filepath.Join(root, "projects", "*", "*.jsonl")
		matches, _ := filepath.Glob(pattern)
		for _, p := range matches {
			base := filepath.Base(p)
			if strings.HasPrefix(base, "agent-") {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.IsDir() || info.Size() == 0 {
				continue
			}
			id := strings.TrimSuffix(base, ".jsonl")
			if !validNativeSessionIDRe.MatchString(id) {
				continue
			}
			s := runner.NativeSession{
				ID:        id,
				Agent:     "claude",
				ConfigDir: cfgDir,
				UpdatedAt: info.ModTime().UnixMilli(),
				SizeBytes: info.Size(),
			}
			peekClaudeMeta(p, &s)
			out = append(out, scannedFile{session: s, path: p})
		}
	}
	return out
}

// newestClaudeInCwd says whether no other session of the same folder was
// written after this one. Claude keeps a folder's sessions in one directory,
// and only the files newer than this one are opened.
func newestClaudeInCwd(path string, info os.FileInfo, cwd string) bool {
	if cwd == "" {
		return false
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.jsonl"))
	for _, p := range matches {
		base := filepath.Base(p)
		if p == path || strings.HasPrefix(base, "agent-") || !validNativeSessionIDRe.MatchString(strings.TrimSuffix(base, ".jsonl")) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() == 0 || !fi.ModTime().After(info.ModTime()) {
			continue
		}
		var o runner.NativeSession
		peekClaudeMeta(p, &o)
		if o.Cwd != "" && filepath.Clean(o.Cwd) == filepath.Clean(cwd) {
			return false
		}
	}
	return true
}

func peekClaudeMeta(path string, s *runner.NativeSession) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, scanHeadBytes))
	sc.Buffer(make([]byte, 0, 16<<10), scanHeadBytes)
	for sc.Scan() {
		var row struct {
			Type        string `json:"type"`
			SessionID   string `json:"sessionId"`
			Cwd         string `json:"cwd"`
			AITitle     string `json:"aiTitle"`
			LastPrompt  string `json:"lastPrompt"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		if row.SessionID != "" && validNativeSessionIDRe.MatchString(row.SessionID) {
			s.ID = row.SessionID
		}
		if s.Cwd == "" && row.Cwd != "" {
			s.Cwd = row.Cwd
		}
		if row.Type == "ai-title" && row.AITitle != "" {
			s.Title = clipLine(row.AITitle, 100)
		}
		if row.Type == "last-prompt" && row.LastPrompt != "" {
			s.LastUser = clipLine(row.LastPrompt, 140)
		}
		if row.Type == "user" && !row.IsSidechain {
			if txt := extractClaudeText(row.Message.Content); txt != "" {
				if s.FirstUser == "" {
					s.FirstUser = clipLine(txt, 140)
				}
				s.LastUser = clipLine(txt, 140)
			}
		}
	}
	if s.Title == "" {
		s.Title = s.FirstUser
	}
}

func scanCodexSessions(home string) []scannedFile {
	root := filepath.Join(home, ".codex", "sessions")
	var out []scannedFile
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		s := runner.NativeSession{
			Agent:     "codex",
			UpdatedAt: info.ModTime().UnixMilli(),
			SizeBytes: info.Size(),
		}
		peekCodexMeta(p, &s)
		if s.ID == "" || !validNativeSessionIDRe.MatchString(s.ID) {
			return nil
		}
		out = append(out, scannedFile{session: s, path: p})
		return nil
	})
	return out
}

func peekCodexMeta(path string, s *runner.NativeSession) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, scanHeadBytes))
	sc.Buffer(make([]byte, 0, 16<<10), scanHeadBytes)
	for sc.Scan() {
		var row struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		switch row.Type {
		case "session_meta":
			var p struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(row.Payload, &p) == nil {
				if p.ID != "" {
					s.ID = p.ID
				}
				if p.Cwd != "" {
					s.Cwd = p.Cwd
				}
			}
		case "turn_context":
			if s.Cwd == "" {
				var p struct {
					Cwd string `json:"cwd"`
				}
				if json.Unmarshal(row.Payload, &p) == nil && p.Cwd != "" {
					s.Cwd = p.Cwd
				}
			}
		case "event_msg":
			var p struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(row.Payload, &p) == nil && p.Type == "user_message" && strings.TrimSpace(p.Message) != "" {
				if s.FirstUser == "" {
					s.FirstUser = clipLine(p.Message, 140)
				}
				s.LastUser = clipLine(p.Message, 140)
			}
		case "response_item":
			var p struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(row.Payload, &p) == nil && p.Type == "message" && p.Role == "user" {
				for _, c := range p.Content {
					if strings.TrimSpace(c.Text) != "" {
						if s.FirstUser == "" {
							s.FirstUser = clipLine(c.Text, 140)
						}
						s.LastUser = clipLine(c.Text, 140)
						break
					}
				}
			}
		}
	}
	if s.Title == "" {
		s.Title = s.FirstUser
	}
}

func scanGeminiSessions(home string) []scannedFile {
	var out []scannedFile
	// Antigravity CLI transcripts: ~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl
	pattern := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript.jsonl")
	matches, _ := filepath.Glob(pattern)
	for _, p := range matches {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		// brain/<uuid>/.system_generated/logs/transcript.jsonl
		uuid := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(p))))
		if !validNativeSessionIDRe.MatchString(uuid) {
			continue
		}
		s := runner.NativeSession{
			ID:        uuid,
			Agent:     "gemini",
			Cwd:       home,
			UpdatedAt: info.ModTime().UnixMilli(),
			SizeBytes: info.Size(),
		}
		peekGeminiMeta(p, &s)
		out = append(out, scannedFile{session: s, path: p})
	}
	return out
}

func peekGeminiMeta(path string, s *runner.NativeSession) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, scanHeadBytes))
	sc.Buffer(make([]byte, 0, 16<<10), scanHeadBytes)
	for sc.Scan() {
		var row struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		if row.Type == "USER_INPUT" {
			if txt := extractGeminiText(row.Content); txt != "" {
				if s.FirstUser == "" {
					s.FirstUser = clipLine(txt, 140)
				}
				s.LastUser = clipLine(txt, 140)
			}
		}
	}
	if s.Title == "" {
		s.Title = s.FirstUser
	}
}

func findNativeSessionFile(home, agentKind, sessionID, configDir string, procs []liveProc) (string, string, error) {
	switch agentKind {
	case "claude":
		var dirs []string
		if configDir != "" {
			dirs = append(dirs, filepath.Clean(configDir))
		}
		dirs = append(dirs, claudeConfigDirs(home, procs)...)
		for _, cfg := range dirs {
			root := filepath.Join(home, ".claude")
			if cfg != "" {
				root = cfg
			}
			matches, _ := filepath.Glob(filepath.Join(root, "projects", "*", sessionID+".jsonl"))
			if len(matches) > 0 {
				return matches[0], cfg, nil
			}
		}
	case "codex":
		var found string
		root := filepath.Join(home, ".codex", "sessions")
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || found != "" || !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil
			}
			if strings.Contains(d.Name(), sessionID) {
				found = p
				return filepath.SkipAll
			}
			var s runner.NativeSession
			peekCodexMeta(p, &s)
			if s.ID == sessionID {
				found = p
				return filepath.SkipAll
			}
			return nil
		})
		if found != "" {
			return found, "", nil
		}
	case "gemini":
		p := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs", "transcript.jsonl")
		if _, err := os.Stat(p); err == nil {
			return p, "", nil
		}
	default:
		return "", "", fmt.Errorf("unsupported agent %q", agentKind)
	}
	return "", "", os.ErrNotExist
}

// tailCopy writes the last n bytes of path, from the first whole line on,
// to a private temporary file and returns its name.
func tailCopy(path string, n int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if _, err := f.Seek(info.Size()-n, io.SeekStart); err != nil {
		return "", err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	if _, err := r.ReadString('\n'); err != nil { // skip the partial first line
		return "", err
	}
	out, err := os.CreateTemp("", "papaya-transcript-*.jsonl")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		os.Remove(out.Name())
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func readNativeTranscript(home, agentKind, sessionID, configDir string, maxItems int, procs []liveProc) (*runner.NativeTranscript, error) {
	filePath, resolvedCfgDir, err := findNativeSessionFile(home, agentKind, sessionID, configDir, procs)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}
	// A transcript larger than the limit is read from its end: the history
	// shown is the most recent turns anyway (maxItems), and the resumed
	// session itself reads the whole file on the machine.
	parsePath, tailed := filePath, false
	if info.Size() > maxTranscriptBytes {
		tmp, err := tailCopy(filePath, maxTranscriptBytes)
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp)
		parsePath, tailed = tmp, true
	}

	sess := runner.NativeSession{
		ID:        sessionID,
		Agent:     agentKind,
		ConfigDir: resolvedCfgDir,
		UpdatedAt: info.ModTime().UnixMilli(),
		SizeBytes: info.Size(),
	}
	var items []runner.ImportedItem
	switch agentKind {
	case "claude":
		peekClaudeMeta(filePath, &sess)
		items, err = parseClaudeTranscript(parsePath)
	case "codex":
		peekCodexMeta(filePath, &sess)
		items, err = parseCodexTranscript(parsePath)
	case "gemini":
		sess.Cwd = home
		peekGeminiMeta(filePath, &sess)
		items, err = parseGeminiTranscript(parsePath)
	default:
		return nil, fmt.Errorf("unsupported agent %q", agentKind)
	}
	if err != nil {
		return nil, err
	}

	// Check if this session is live right now.
	if agentKind == "claude" {
		// Only the sessions beside this one can share its folder: reading the
		// head of every session on the machine took up to 26 s on a box with
		// thousands of them.
		m := sess
		if m.ConfigDir != "" && filepath.Clean(m.ConfigDir) == filepath.Join(home, ".claude") {
			m.ConfigDir = ""
		}
		newest := newestClaudeInCwd(filePath, info, sess.Cwd)
		sess.Live, sess.LivePID, sess.TmuxSession, sess.TmuxPane = matchLiveSession(m, filePath, procs, newest)
	} else {
		allScanned := scanNativeSessions(home, agentKind, defaultScanLimit, procs)
		newestInCwd := false
		for _, sc := range allScanned {
			if sc.ID == sessionID {
				sess.Live = sc.Live
				sess.LivePID = sc.LivePID
				sess.TmuxSession = sc.TmuxSession
				sess.TmuxPane = sc.TmuxPane
				newestInCwd = true
				break
			}
		}
		if !newestInCwd {
			live, pid, ts, tp := matchLiveSession(sess, filePath, procs, false)
			sess.Live, sess.LivePID, sess.TmuxSession, sess.TmuxPane = live, pid, ts, tp
		}
	}

	total := len(items)
	truncated := tailed
	if total > maxItems {
		items = items[total-maxItems:]
		truncated = true
	}
	return &runner.NativeTranscript{
		Session:    sess,
		Items:      items,
		TotalItems: total,
		Truncated:  truncated,
	}, nil
}

func parseClaudeTranscript(path string) ([]runner.ImportedItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []runner.ImportedItem
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxTranscriptBytes) // a long line (an image) must not end the parse early
	for sc.Scan() {
		var row struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Timestamp   string `json:"timestamp"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.IsSidechain {
			continue
		}
		ts := parseTS(row.Timestamp)
		switch row.Type {
		case "user":
			if txt := extractClaudeText(row.Message.Content); txt != "" {
				out = append(out, runner.ImportedItem{Kind: "user", Text: clipText(txt, maxItemTextBytes), Timestamp: ts})
			}
		case "assistant":
			items := extractClaudeAssistant(row.Message.Content, ts)
			out = append(out, items...)
		}
	}
	return out, nil
}

func extractClaudeText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				parts = append(parts, strings.TrimSpace(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractClaudeAssistant(raw json.RawMessage, ts int64) []runner.ImportedItem {
	var out []runner.ImportedItem
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if strings.TrimSpace(s) != "" {
			out = append(out, runner.ImportedItem{Kind: "assistant", Text: clipText(strings.TrimSpace(s), maxItemTextBytes), Timestamp: ts})
		}
		return out
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return out
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				out = append(out, runner.ImportedItem{Kind: "assistant", Text: clipText(strings.TrimSpace(b.Text), maxItemTextBytes), Timestamp: ts})
			}
		case "tool_use":
			if b.Name != "" {
				out = append(out, runner.ImportedItem{Kind: "tool", ToolName: b.Name, Timestamp: ts})
			}
		}
	}
	return out
}

func parseCodexTranscript(path string) ([]runner.ImportedItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []runner.ImportedItem
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxTranscriptBytes) // a long line (an image) must not end the parse early
	for sc.Scan() {
		var row struct {
			Type      string          `json:"type"`
			Timestamp string          `json:"timestamp"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		ts := parseTS(row.Timestamp)
		switch row.Type {
		case "event_msg":
			var p struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(row.Payload, &p) != nil {
				continue
			}
			if p.Type == "user_message" && strings.TrimSpace(p.Message) != "" {
				out = append(out, runner.ImportedItem{Kind: "user", Text: clipText(strings.TrimSpace(p.Message), maxItemTextBytes), Timestamp: ts})
			} else if p.Type == "agent_message" && strings.TrimSpace(p.Message) != "" {
				out = append(out, runner.ImportedItem{Kind: "assistant", Text: clipText(strings.TrimSpace(p.Message), maxItemTextBytes), Timestamp: ts})
			}
		case "response_item":
			var p struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Name    string `json:"name"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(row.Payload, &p) != nil {
				continue
			}
			switch p.Type {
			case "function_call", "custom_tool_call":
				if p.Name != "" {
					out = append(out, runner.ImportedItem{Kind: "tool", ToolName: p.Name, Timestamp: ts})
				}
			case "message":
				if p.Role != "user" && p.Role != "assistant" {
					continue
				}
				var parts []string
				for _, c := range p.Content {
					if strings.TrimSpace(c.Text) != "" {
						parts = append(parts, strings.TrimSpace(c.Text))
					}
				}
				if len(parts) > 0 {
					kind := "user"
					if p.Role == "assistant" {
						kind = "assistant"
					}
					out = append(out, runner.ImportedItem{Kind: kind, Text: clipText(strings.Join(parts, "\n"), maxItemTextBytes), Timestamp: ts})
				}
			}
		}
	}
	return out, nil
}

func parseGeminiTranscript(path string) ([]runner.ImportedItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []runner.ImportedItem
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxTranscriptBytes) // a long line (an image) must not end the parse early
	for sc.Scan() {
		var row struct {
			Type      string          `json:"type"`
			CreatedAt string          `json:"created_at"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		ts := parseTS(row.CreatedAt)
		switch row.Type {
		case "USER_INPUT":
			if txt := extractGeminiText(row.Content); txt != "" {
				out = append(out, runner.ImportedItem{Kind: "user", Text: clipText(txt, maxItemTextBytes), Timestamp: ts})
			}
		case "PLANNER_RESPONSE":
			txt, tools := extractGeminiPlanner(row.Content)
			for _, tn := range tools {
				out = append(out, runner.ImportedItem{Kind: "tool", ToolName: tn, Timestamp: ts})
			}
			if txt != "" {
				out = append(out, runner.ImportedItem{Kind: "assistant", Text: clipText(txt, maxItemTextBytes), Timestamp: ts})
			}
		}
	}
	return out, nil
}

func extractGeminiText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Text        string `json:"text"`
		UserMessage string `json:"user_message"`
		Message     string `json:"message"`
		Parts       []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		for _, v := range []string{obj.Text, obj.UserMessage, obj.Message} {
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		var parts []string
		for _, p := range obj.Parts {
			if strings.TrimSpace(p.Text) != "" {
				parts = append(parts, strings.TrimSpace(p.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractGeminiPlanner(raw json.RawMessage) (string, []string) {
	if len(raw) == 0 {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), nil
	}
	var obj struct {
		Response  string `json:"response"`
		Text      string `json:"text"`
		ToolCalls []struct {
			Name string `json:"name"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return "", nil
	}
	var tools []string
	for _, tc := range obj.ToolCalls {
		if tc.Name != "" {
			tools = append(tools, tc.Name)
		}
	}
	txt := strings.TrimSpace(obj.Response)
	if txt == "" {
		txt = strings.TrimSpace(obj.Text)
	}
	return txt, tools
}

func parseTS(s string) int64 {
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli()
	}
	return 0
}

func clipLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > max {
		return strings.TrimSpace(s[:max]) + "…"
	}
	return s
}

func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
