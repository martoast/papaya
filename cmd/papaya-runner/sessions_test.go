package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanAndReadAllThreeProviders(t *testing.T) {
	home := t.TempDir()

	// 1. Fake Claude session JSONL
	claudeDir := filepath.Join(home, ".claude", "projects", "-home-alex-proj")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeFile := filepath.Join(claudeDir, "11111111-2222-3333-4444-555555555555.jsonl")
	claudeContent := "" +
		`{"type":"ai-title","sessionId":"11111111-2222-3333-4444-555555555555","aiTitle":"Fix login bug"}` + "\n" +
		`{"type":"user","sessionId":"11111111-2222-3333-4444-555555555555","cwd":"/home/alex/proj","timestamp":"2026-12-06T01:00:00Z","message":{"role":"user","content":"Check auth.go please"}}` + "\n" +
		`{"type":"assistant","sessionId":"11111111-2222-3333-4444-555555555555","timestamp":"2026-12-06T01:00:05Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","input":{"file_path":"auth.go"}},{"type":"text","text":"I found a nil deref in auth.go."}]}}` + "\n" +
		`{"type":"user","isSidechain":true,"sessionId":"11111111-2222-3333-4444-555555555555","message":{"role":"user","content":"Sidechain internal prompt"}}` + "\n"
	if err := os.WriteFile(claudeFile, []byte(claudeContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Fake Codex session JSONL
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "06")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexFile := filepath.Join(codexDir, "rollout-2026-12-06-aaaa-bbbb.jsonl")
	codexContent := "" +
		`{"type":"session_meta","timestamp":"2026-12-06T02:00:00Z","payload":{"id":"codex-sess-aaaa","cwd":"/home/alex/codex-app"}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-06T02:00:01Z","payload":{"type":"user_message","message":"Run the build"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-06T02:00:02Z","payload":{"type":"function_call","name":"shell_command"}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-06T02:00:03Z","payload":{"type":"agent_message","message":"Build passed."}}` + "\n"
	if err := os.WriteFile(codexFile, []byte(codexContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Fake Gemini / Antigravity CLI transcript JSONL
	gemDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "gem-uuid-9999", ".system_generated", "logs")
	if err := os.MkdirAll(gemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gemFile := filepath.Join(gemDir, "transcript.jsonl")
	gemContent := "" +
		`{"type":"USER_INPUT","created_at":"2026-12-06T03:00:00Z","content":"Summarize the diff"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-06T03:00:04Z","content":{"response":"Two files changed.","tool_calls":[{"name":"run_command"}]}}` + "\n"
	if err := os.WriteFile(gemFile, []byte(gemContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Set distinct mtimes so ordering is deterministic (gemini newest, codex middle, claude oldest).
	now := time.Now()
	_ = os.Chtimes(claudeFile, now.Add(-3*time.Minute), now.Add(-3*time.Minute))
	_ = os.Chtimes(codexFile, now.Add(-2*time.Minute), now.Add(-2*time.Minute))
	_ = os.Chtimes(gemFile, now.Add(-1*time.Minute), now.Add(-1*time.Minute))

	// Simulate a live Claude process running in tmux tab "Henry2" for /home/alex/proj.
	procs := []liveProc{
		{PID: 4242, Agent: "claude", Cmdline: "claude --resume 11111111-2222-3333-4444-555555555555", Cwd: "/home/alex/proj", TmuxSession: "Henry2", TmuxPane: "%7"},
	}

	scanned := scanNativeSessions(home, "", 20, procs)
	if len(scanned) != 3 {
		t.Fatalf("expected 3 scanned sessions, got %d: %+v", len(scanned), scanned)
	}
	if scanned[0].Agent != "gemini" || scanned[0].ID != "gem-uuid-9999" || scanned[0].Live {
		t.Fatalf("unexpected gemini scan: %+v", scanned[0])
	}
	if scanned[1].Agent != "codex" || scanned[1].ID != "codex-sess-aaaa" || scanned[1].Cwd != "/home/alex/codex-app" {
		t.Fatalf("unexpected codex scan: %+v", scanned[1])
	}
	if scanned[2].Agent != "claude" || scanned[2].Title != "Fix login bug" || !scanned[2].Live || scanned[2].TmuxSession != "Henry2" || scanned[2].TmuxPane != "%7" {
		t.Fatalf("unexpected claude scan: %+v", scanned[2])
	}

	// Read Claude transcript: 1 user + 1 tool + 1 assistant (sidechain skipped).
	trClaude, err := readNativeTranscript(home, "claude", "11111111-2222-3333-4444-555555555555", "", 50, procs)
	if err != nil {
		t.Fatalf("read claude: %v", err)
	}
	if !trClaude.Session.Live || trClaude.Session.LivePID != 4242 {
		t.Fatalf("expected live claude session, got %+v", trClaude.Session)
	}
	if len(trClaude.Items) != 3 || trClaude.Items[0].Kind != "user" || trClaude.Items[1].Kind != "tool" || trClaude.Items[1].ToolName != "Read" || trClaude.Items[2].Kind != "assistant" {
		t.Fatalf("unexpected claude items: %+v", trClaude.Items)
	}

	// Read Codex transcript: 1 user + 1 tool + 1 assistant.
	trCodex, err := readNativeTranscript(home, "codex", "codex-sess-aaaa", "", 50, nil)
	if err != nil {
		t.Fatalf("read codex: %v", err)
	}
	if len(trCodex.Items) != 3 || trCodex.Items[0].Text != "Run the build" || trCodex.Items[1].ToolName != "shell_command" || trCodex.Items[2].Text != "Build passed." {
		t.Fatalf("unexpected codex items: %+v", trCodex.Items)
	}

	// Read Gemini transcript: 1 user + 1 tool + 1 assistant.
	trGem, err := readNativeTranscript(home, "gemini", "gem-uuid-9999", "", 50, nil)
	if err != nil {
		t.Fatalf("read gemini: %v", err)
	}
	if len(trGem.Items) != 3 || trGem.Items[0].Text != "Summarize the diff" || trGem.Items[1].ToolName != "run_command" || trGem.Items[2].Text != "Two files changed." {
		t.Fatalf("unexpected gemini items: %+v", trGem.Items)
	}

	// Truncation works when maxItems < total.
	trShort, err := readNativeTranscript(home, "claude", "11111111-2222-3333-4444-555555555555", "", 2, nil)
	if err != nil || !trShort.Truncated || len(trShort.Items) != 2 || trShort.TotalItems != 3 {
		t.Fatalf("expected truncated 2/3, got %+v err=%v", trShort, err)
	}
}

func TestClaudeProfileConfigDirAndTmuxPreference(t *testing.T) {
	home := t.TempDir()
	profileDir := filepath.Join(home, ".claude-profiles", "account2")
	profProj := filepath.Join(profileDir, "projects", "-home-hp")
	if err := os.MkdirAll(profProj, 0o755); err != nil {
		t.Fatal(err)
	}
	profFile := filepath.Join(profProj, "22222222-3333-4444-5555-666666666666.jsonl")
	content := `{"type":"user","sessionId":"22222222-3333-4444-5555-666666666666","cwd":"/home/hp","message":{"role":"user","content":"Henry2 task"}}` + "\n"
	if err := os.WriteFile(profFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// One non-tmux claude in /home/hp (default profile) and one tmux claude in /home/hp (account2 profile).
	procs := []liveProc{
		{PID: 1000, Agent: "claude", Cmdline: "claude", Cwd: "/home/hp", ConfigDir: ""},
		{PID: 28432, Agent: "claude", Cmdline: "claude", Cwd: "/home/hp", ConfigDir: profileDir, TmuxSession: "papaya-Henry2", TmuxPane: "%0"},
	}

	scanned := scanNativeSessions(home, "claude", 20, procs)
	if len(scanned) != 1 {
		t.Fatalf("expected 1 profile session, got %d: %+v", len(scanned), scanned)
	}
	s := scanned[0]
	if s.ConfigDir != profileDir || !s.Live || s.TmuxSession != "papaya-Henry2" || s.TmuxPane != "%0" {
		t.Fatalf("unexpected profile session: %+v", s)
	}
	tr, err := readNativeTranscript(home, "claude", s.ID, "", 50, procs)
	if err != nil {
		t.Fatalf("read profile transcript: %v", err)
	}
	if tr.Session.ConfigDir != profileDir || len(tr.Items) != 1 || tr.Items[0].Text != "Henry2 task" {
		t.Fatalf("unexpected profile transcript: %+v", tr)
	}
}

func TestClassifyIgnoresCodexDaemon(t *testing.T) {
	if k := classifyAgentCmd("/home/a/.codex/packages/app-server-daemon/releases/0.174.0/bin/codex app-server daemon pid-update-loop"); k != "" {
		t.Fatalf("daemon classified as %q", k)
	}
	if k := classifyAgentCmd("/usr/local/bin/codex app-server"); k != "codex" {
		t.Fatalf("a chat's codex app-server classified as %q", k)
	}
}

// Reading one session marks it live by its folder only while no newer session
// of that folder exists.
func TestReadClaudeLiveOnlyWhenNewestInFolder(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-w")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(id string, age time.Duration) {
		p := filepath.Join(dir, id+".jsonl")
		row := `{"type":"user","sessionId":"` + id + `","cwd":"/w","message":{"role":"user","content":"hi"}}` + "\n"
		if err := os.WriteFile(p, []byte(row), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	older, newer := "11111111-2222-3333-4444-555555555555", "22222222-3333-4444-5555-666666666666"
	write(older, time.Hour)
	write(newer, time.Minute)
	procs := []liveProc{{PID: 7, Agent: "claude", Cmdline: "claude", Cwd: "/w"}}
	for id, want := range map[string]bool{older: false, newer: true} {
		for _, cfg := range []string{"", filepath.Join(home, ".claude")} {
			tr, err := readNativeTranscript(home, "claude", id, cfg, 50, procs)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Session.Live != want {
				t.Errorf("%s (config %q): live = %v, want %v", id, cfg, tr.Session.Live, want)
			}
		}
	}
}
