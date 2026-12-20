package main

import (
	"path/filepath"
	"testing"
)

// A teammate's own account gets a home of its own; without a key the thread's
// home is unchanged, so existing sessions (Codex homes) still resume.
func TestAgentHomeKey(t *testing.T) {
	dir := t.TempDir()
	base, err := agentHome(dir)
	if err != nil || base != filepath.Join(dir, "agent-home") {
		t.Fatalf("the thread's own home: %q %v", base, err)
	}
	same, err := agentHome(dir, "")
	if err != nil || same != base {
		t.Fatalf("no key keeps the home: %q %v", same, err)
	}
	own, err := agentHome(dir, "0a1b2c3d4e5f")
	if err != nil || own != filepath.Join(dir, "agent-home-0a1b2c3d4e5f") {
		t.Fatalf("a payer's home: %q %v", own, err)
	}
	if _, err := agentHome(dir, "../x"); err == nil {
		t.Fatal("a key that is not hex was taken")
	}
}
