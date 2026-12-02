package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	runnerVersion     = "0.1.0"
	maxStderrLogBytes = 2 << 20 // 2 MB cap on agent stderr.log
	stderrTailBytes   = 2048    // last 2,048 bytes reported in EventExit.Stderr
)

// Meta is persisted at <threadDir>/meta.json to identify the runner and agent
// across hub restarts and prevent killing an unrelated process after PID reuse.
type Meta struct {
	Thread      string `json:"thread"`
	LogID       string `json:"logId,omitempty"` // random id made when the thread's log was created
	Proc        string `json:"proc"`            // "<runner start id>.<n>" (12 R1)
	RunnerPID   int    `json:"runnerPid"`
	RunnerStart string `json:"runnerStart,omitempty"`
	AgentPID    int    `json:"agentPid"`
	AgentStart  string `json:"agentStart,omitempty"`
	BootID      string `json:"bootId,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	UpdatedAt   int64  `json:"updatedAt"`
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ensurePrivateDir creates dir (0700) if absent, then verifies it is owned by
// the effective user with mode 0700 and that every ancestor up to stopAt
// (typically $HOME) is not group- or world-writable (12 Part 5 T3).
func ensurePrivateDir(dir, stopAt string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return checkPrivateDir(dir, stopAt)
}

func checkPrivateDir(dir, stopAt string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %04o; must be 0700", dir, info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot verify owner of %s", dir)
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is owned by uid %d; expected %d", dir, st.Uid, os.Geteuid())
	}
	return checkAncestorsNotWritable(dir, stopAt)
}

// checkOwnedDir verifies dir is a directory owned by the effective user (12 T3).
func checkOwnedDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot verify owner of %s", dir)
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is owned by uid %d; expected %d", dir, st.Uid, os.Geteuid())
	}
	return nil
}

func checkAncestorsNotWritable(dir, stopAt string) error {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var absStop string
	if stopAt != "" {
		if s, err := filepath.Abs(stopAt); err == nil {
			absStop = filepath.Clean(s)
		}
	}

	cur := filepath.Dir(absDir)
	for {
		if absStop != "" && !strings.HasPrefix(cur, absStop) && cur != absStop {
			break
		}
		info, err := os.Lstat(cur)
		if err != nil {
			return fmt.Errorf("ancestor %s: %w", cur, err)
		}
		if info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("ancestor %s has mode %04o (group/world writable)", cur, info.Mode().Perm())
		}
		if cur == absStop {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

func writeMeta(dir string, m Meta) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(dir, "meta.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "meta.json"))
}

func readMeta(dir string) (Meta, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return Meta{}, err
	}
	return m, nil
}

func procStartTime(pid int) string {
	if pid <= 0 || runtime.GOOS != "linux" {
		return ""
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	idx := strings.LastIndexByte(string(raw), ')')
	if idx < 0 || idx+2 >= len(raw) {
		return ""
	}
	fields := strings.Fields(string(raw[idx+2:]))
	if len(fields) <= 19 {
		return ""
	}
	// Treat zombie ('Z') and dead ('X') processes as exited.
	if fields[0] == "Z" || fields[0] == "X" {
		return ""
	}
	return fields[19]
}

func currentBootID() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func processMatches(pid int, startTime, bootID string) bool {
	if pid <= 0 {
		return false
	}
	if bootID != "" {
		if cur := currentBootID(); cur != "" && cur != bootID {
			return false
		}
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if startTime != "" {
		cur := procStartTime(pid)
		if cur == "" || cur != startTime {
			return false
		}
	}
	return true
}

// pgidAlive reports whether any non-zombie process still belongs to process
// group pgid. Fails safe (returns true) if membership cannot be ruled out.
func pgidAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	if err != nil {
		// EPERM or other error: cannot confirm group is gone.
		return true
	}
	if runtime.GOOS != "linux" {
		return true
	}
	entries, rerr := os.ReadDir("/proc")
	if rerr != nil {
		return true
	}
	pgidStr := strconv.Itoa(pgid)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) == 0 || name[0] < '0' || name[0] > '9' {
			continue
		}
		raw, err := os.ReadFile("/proc/" + name + "/stat")
		if err != nil {
			continue
		}
		idx := strings.LastIndexByte(string(raw), ')')
		if idx < 0 || idx+2 >= len(raw) {
			continue
		}
		fields := strings.Fields(string(raw[idx+2:]))
		if len(fields) <= 2 {
			continue
		}
		if fields[2] == pgidStr && fields[0] != "Z" && fields[0] != "X" {
			return true
		}
	}
	return false
}

// cappedFileWriter appends to stderr.log up to maxBytes and retains the last
// stderrTailBytes in memory for EventExit.Stderr.
type cappedFileWriter struct {
	mu       sync.Mutex
	f        *os.File
	written  int64
	maxBytes int64
	tail     []byte
}

func openCappedFile(path string, maxBytes int64) (*cappedFileWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &cappedFileWriter{f: f, written: info.Size(), maxBytes: maxBytes}, nil
}

func (w *cappedFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(p) >= stderrTailBytes {
		w.tail = append(w.tail[:0], p[len(p)-stderrTailBytes:]...)
	} else {
		w.tail = append(w.tail, p...)
		if len(w.tail) > stderrTailBytes {
			w.tail = append(w.tail[:0], w.tail[len(w.tail)-stderrTailBytes:]...)
		}
	}

	if w.f == nil || w.written >= w.maxBytes {
		return len(p), nil
	}
	rem := w.maxBytes - w.written
	toWrite := p
	if int64(len(toWrite)) > rem {
		toWrite = toWrite[:rem]
	}
	n, err := w.f.Write(toWrite)
	w.written += int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}

func (w *cappedFileWriter) Tail() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.tail)
}

func (w *cappedFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
