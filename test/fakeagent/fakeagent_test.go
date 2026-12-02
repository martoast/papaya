package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testdataPath(name string) string {
	return filepath.Join("..", "..", "internal", "agent", "claude", "testdata", name)
}

func TestReplayPlainToolAndPatchIDs(t *testing.T) {
	cfg := parseConfig([]string{
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--permission-prompt-tool", "stdio",
		"--permission-mode", "default",
		"--session-id", "sess-live-1",
		"--fixture", testdataPath("01-plain-tool.ndjson"),
		"--fast",
	})

	in := strings.Join([]string{
		`{"type":"control_request","request_id":"live-req-99","request":{"subtype":"initialize"}}`,
		`{"type":"user","message":{"role":"user","content":"run ls"},"uuid":"live-uuid-77"}`,
	}, "\n") + "\n"

	var out, errBuf bytes.Buffer
	code, err := run(cfg, strings.NewReader(in), &out, &errBuf)
	require.NoError(t, err)
	require.Equal(t, 0, code)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Greater(t, len(lines), 5)
	require.Contains(t, lines[0], `"request_id":"live-req-99"`)
	require.Contains(t, out.String(), `"command_uuid":"live-uuid-77"`)
	require.Contains(t, out.String(), `"session_id":"sess-live-1"`)
	require.Contains(t, out.String(), `"type":"result"`)
	require.Contains(t, lines[len(lines)-1], `"completed"`)
}

func TestReplayApprovePausesForControlResponse(t *testing.T) {
	cfg := config{
		fixture: testdataPath("02-approve.ndjson"),
		fast:    true,
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan int, 1)
	go func() {
		code, _ := run(cfg, inR, outW, io.Discard)
		outW.Close()
		done <- code
	}()

	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 4<<20)

	// Step 1: initialize.
	_, err := io.WriteString(inW, `{"type":"control_request","request_id":"init-1","request":{"subtype":"initialize"}}`+"\n")
	require.NoError(t, err)
	require.True(t, sc.Scan())
	require.Contains(t, sc.Text(), `"request_id":"init-1"`)

	// Step 2: user prompt triggers can_use_tool control_request and pauses.
	_, err = io.WriteString(inW, `{"type":"user","message":{"role":"user","content":"touch d.txt"},"uuid":"u1"}`+"\n")
	require.NoError(t, err)

	var reqID string
	for sc.Scan() {
		line := sc.Text()
		var env struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal([]byte(line), &env) == nil && env.Type == "control_request" && env.Request.Subtype == "can_use_tool" {
			reqID = env.RequestID
			break
		}
	}
	require.NotEmpty(t, reqID, "expected can_use_tool control_request from 02-approve.ndjson")

	// Step 3: send control_response asynchronously (io.Pipe is unbuffered and
	// 02-approve.ndjson may emit trailing status lines right after can_use_tool).
	go func() {
		_, _ = io.WriteString(inW, `{"type":"control_response","response":{"subtype":"success","request_id":"`+reqID+`","response":{"behavior":"allow"}}}`+"\n")
		_ = inW.Close()
	}()

	sawResult := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"type":"result"`) {
			sawResult = true
		}
	}
	require.True(t, sawResult)
	require.Equal(t, 0, <-done)
}

func TestFaultSwitchesCrashAfterSlowBootAndSynthetic(t *testing.T) {
	// Crash mid-turn after 3 lines.
	cfg := config{
		fixture:    testdataPath("01-plain-tool.ndjson"),
		crashAfter: 3,
		crashCode:  42,
	}
	in := `{"type":"control_request","request_id":"r1","request":{"subtype":"initialize"}}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"hi"},"uuid":"u1"}` + "\n"
	var out bytes.Buffer
	code, err := run(cfg, strings.NewReader(in), &out, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 42, code)
	require.Len(t, strings.Split(strings.TrimSpace(out.String()), "\n"), 3)

	// Slow boot + synthetic fallback (no fixture).
	start := time.Now()
	var synOut bytes.Buffer
	code, err = run(config{slowBoot: 60 * time.Millisecond}, strings.NewReader(in), &synOut, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
	require.Contains(t, synOut.String(), `"fakeagent: hi"`)
}

func TestHangStopIgnoresSIGTERMUntilSIGKILL(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fakeagent")
	build := exec.Command("go", "build", "-o", bin, ".")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	cmd := exec.Command(bin, "--hang-stop")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)

	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	// Confirm the process is running and signal handler is installed.
	_, err = io.WriteString(stdin, `{"type":"control_request","request_id":"r1","request":{"subtype":"initialize"}}`+"\n")
	require.NoError(t, err)
	sc := bufio.NewScanner(stdout)
	require.True(t, sc.Scan())
	require.Contains(t, sc.Text(), `"request_id":"r1"`)

	// Send SIGTERM: --hang-stop must ignore it.
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	select {
	case err := <-waitDone:
		t.Fatalf("fakeagent exited on SIGTERM despite --hang-stop: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	// Escalate to SIGKILL -> exits promptly.
	require.NoError(t, cmd.Process.Signal(syscall.SIGKILL))
	select {
	case err := <-waitDone:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("fakeagent did not exit after SIGKILL")
	}
}
