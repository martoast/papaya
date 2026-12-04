package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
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

// TestApprovalOraclePositiveAndNegativeCases verifies B3 BLOCKING 1 across
// 02-approve, 03-deny, and 07-question:
//   - Positive replay succeeds with the recorded outcome-relevant fields (even
//     when optional metadata like description/questions/toolUseID is omitted).
//   - Wrong-content negatives with the CORRECT request_id and decision fail at
//     the answer step and emit NO subsequent recorded result.
//   - Wrong request_id, wrong decision, and next user message before answer
//     all fail without emitting a result.
func TestApprovalOraclePositiveAndNegativeCases(t *testing.T) {
	runFixtureCase := func(t *testing.T, fixtureName string, replyFn func(reqID string) string) (code int, out string, err error) {
		t.Helper()
		cfg := config{
			fixture: testdataPath(fixtureName),
			fast:    true,
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()

		type res struct {
			code int
			err  error
		}
		done := make(chan res, 1)
		go func() {
			c, e := run(cfg, inR, outW, io.Discard)
			outW.Close()
			done <- res{code: c, err: e}
		}()

		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), 4<<20)

		var collected strings.Builder
		_, werr := io.WriteString(inW, `{"type":"control_request","request_id":"init-1","request":{"subtype":"initialize"}}`+"\n")
		require.NoError(t, werr)
		require.True(t, sc.Scan())
		collected.WriteString(sc.Text() + "\n")

		_, werr = io.WriteString(inW, `{"type":"user","message":{"role":"user","content":"run fixture"},"uuid":"u1"}`+"\n")
		require.NoError(t, werr)

		var reqID string
		for sc.Scan() {
			line := sc.Text()
			collected.WriteString(line + "\n")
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
		require.NotEmpty(t, reqID)

		go func() {
			_, _ = io.WriteString(inW, replyFn(reqID)+"\n")
			_ = inW.Close()
		}()

		for sc.Scan() {
			collected.WriteString(sc.Text() + "\n")
		}
		r := <-done
		return r.code, collected.String(), r.err
	}

	// --- 02-approve.ndjson ---
	t.Run("02_approve_valid_allow_succeeds", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"command":"touch d.txt"}}}}`
		})
		require.NoError(t, err)
		require.Equal(t, 0, code)
		require.Contains(t, out, `"type":"result"`)
	})

	t.Run("02_approve_wrong_command_with_correct_id_and_decision_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"command":"rm -rf /"}}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), `step 3`)
		require.Contains(t, err.Error(), `updatedInput["command"]`)
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("02_approve_missing_updatedInput_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow"}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "updatedInput")
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("02_approve_wrong_request_id_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(_ string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"wrong-id-999","response":{"behavior":"allow","updatedInput":{"command":"touch d.txt"}}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "request_id")
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("02_approve_wrong_decision_deny_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"deny","message":"no"}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "behavior")
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("02_approve_next_user_message_before_answer_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(_ string) string {
			return `{"type":"user","message":{"role":"user","content":"skip approval"},"uuid":"u2"}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.NotContains(t, out, `"type":"result"`)
		require.NotContains(t, out, `"fakeagent:"`)
	})

	// --- 03-deny.ndjson ---
	t.Run("03_deny_valid_deny_succeeds", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "03-deny.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"deny","message":"user denied command"}}}`
		})
		require.NoError(t, err)
		require.Equal(t, 0, code)
		require.Contains(t, out, `"type":"result"`)
	})

	t.Run("03_deny_empty_message_with_correct_id_and_decision_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "03-deny.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"deny","message":""}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "step 3")
		require.Contains(t, err.Error(), "message")
		require.NotContains(t, out, `"type":"result"`)
	})

	// --- 07-question.ndjson ---
	t.Run("07_question_valid_answer_succeeds", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "07-question.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"answers":{"Which colour do you choose?":"Red"}}}}}`
		})
		require.NoError(t, err)
		require.Equal(t, 0, code)
		require.Contains(t, out, `"type":"result"`)
	})

	t.Run("07_question_wrong_choice_with_correct_id_and_decision_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "07-question.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"answers":{"Which colour do you choose?":"Blue"}}}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "step 3")
		require.Contains(t, err.Error(), `updatedInput["answers"]`)
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("07_question_wrong_question_key_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "07-question.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"answers":{"Unrelated question?":"Red"}}}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "step 3")
		require.NotContains(t, out, `"type":"result"`)
	})

	t.Run("allow_unexpected_top_level_key_rejected", func(t *testing.T) {
		code, out, err := runFixtureCase(t, "02-approve.ndjson", func(reqID string) string {
			return `{"type":"control_response","response":{"subtype":"success","request_id":"` + reqID + `","response":{"behavior":"allow","updatedInput":{"command":"touch d.txt","extra_unlisted_key":"unexpected"}}}}`
		})
		require.Error(t, err)
		require.NotEqual(t, 0, code)
		require.Contains(t, err.Error(), "step 3")
		require.Contains(t, err.Error(), "unexpected key")
		require.NotContains(t, out, `"type":"result"`)
	})
}

func TestFixtureValidationMalformedDirAndIncompleteEOF(t *testing.T) {
	// Malformed direction rejected with line number.
	badPath := filepath.Join(t.TempDir(), "bad.ndjson")
	require.NoError(t, os.WriteFile(badPath, []byte(`{"dir":"sideways","line":{"type":"user"}}`+"\n"), 0o600))
	code, err := run(config{fixture: badPath}, strings.NewReader(""), io.Discard, io.Discard)
	require.Error(t, err)
	require.NotEqual(t, 0, code)
	require.Contains(t, err.Error(), "invalid dir")

	// Incomplete input at EOF rejected with step number.
	in := `{"type":"control_request","request_id":"r1","request":{"subtype":"initialize"}}` + "\n"
	var out bytes.Buffer
	code, err = run(config{fixture: testdataPath("01-plain-tool.ndjson"), fast: true}, strings.NewReader(in), &out, io.Discard)
	require.Error(t, err)
	require.NotEqual(t, 0, code)
	require.Contains(t, err.Error(), "step 2/")
}

func TestFaultSwitchesCrashMidTurnSlowBootAndMultiTurnSynthetic(t *testing.T) {
	// Crash mid-turn after 4 lines: user turn must have started, NO result emitted.
	cfg := config{
		fixture:    testdataPath("01-plain-tool.ndjson"),
		crashAfter: 4,
		crashCode:  42,
	}
	in := `{"type":"control_request","request_id":"r1","request":{"subtype":"initialize"}}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"hi"},"uuid":"u1"}` + "\n"
	var out bytes.Buffer
	code, err := run(cfg, strings.NewReader(in), &out, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 42, code)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 4)
	require.Contains(t, out.String(), `"state":"started"`, "user turn must have started before crash")
	require.NotContains(t, out.String(), `"type":"result"`, "no result may be emitted before mid-turn crash")

	// Multi-turn synthetic mode + slow boot + real control outcome shapes.
	start := time.Now()
	multiIn := strings.Join([]string{
		`{"type":"control_request","request_id":"c1","request":{"subtype":"initialize"}}`,
		`{"type":"control_request","request_id":"c2","request":{"subtype":"set_permission_mode","mode":"acceptEdits"}}`,
		`{"type":"user","message":{"role":"user","content":"turn one"},"uuid":"u-turn-1"}`,
		`{"type":"user","message":{"role":"user","content":"turn two"},"uuid":"u-turn-2"}`,
	}, "\n") + "\n"
	var synOut bytes.Buffer
	code, err = run(config{synthetic: true, slowBoot: 60 * time.Millisecond}, strings.NewReader(multiIn), &synOut, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)

	body := synOut.String()
	// set_permission_mode must return its actual effective mode.
	require.Contains(t, body, `"request_id":"c2"`)
	require.Contains(t, body, `"mode":"acceptEdits"`)
	// system:init emitted only once across two turns.
	require.Equal(t, 1, strings.Count(body, `"subtype":"init"`))
	// Both turns have distinct message IDs and correlated lifecycle events.
	require.Contains(t, body, `"id":"msg_fake_1"`)
	require.Contains(t, body, `"id":"msg_fake_2"`)
	require.Contains(t, body, `"command_uuid":"u-turn-1"`)
	require.Contains(t, body, `"command_uuid":"u-turn-2"`)
	require.Equal(t, 2, strings.Count(body, `"state":"completed"`))
}

// TestHangStopSurvivesStdinEOFAndBothGracefulSignals verifies B3 BLOCKING 2:
// in --hang-stop mode, closing stdin AND sending SIGINT and SIGTERM leaves the
// process alive until forced termination with SIGKILL.
func TestHangStopSurvivesStdinEOFAndBothGracefulSignals(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fakeagent")
	build := exec.Command("go", "build", "-o", bin, ".")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	cmd := exec.Command(bin, "--hang-stop")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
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

	// Close stdin (as papaya-runner Stop does) AND send both SIGINT and SIGTERM.
	require.NoError(t, stdin.Close())
	require.NoError(t, cmd.Process.Signal(syscall.SIGINT))
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	select {
	case err := <-waitDone:
		t.Fatalf("fakeagent exited on stdin EOF + SIGINT + SIGTERM despite --hang-stop: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	// Process must still be alive.
	require.NoError(t, syscall.Kill(cmd.Process.Pid, 0))

	// Escalate to SIGKILL -> exits due to SIGKILL.
	require.NoError(t, cmd.Process.Signal(syscall.SIGKILL))
	select {
	case err := <-waitDone:
		var ee *exec.ExitError
		require.ErrorAs(t, err, &ee)
		ws, ok := ee.Sys().(syscall.WaitStatus)
		require.True(t, ok)
		require.True(t, ws.Signaled())
		require.Equal(t, syscall.SIGKILL, ws.Signal())
	case <-time.After(2 * time.Second):
		t.Fatal("fakeagent did not exit after SIGKILL")
	}
}
