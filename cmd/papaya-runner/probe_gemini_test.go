package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

func TestParseGeminiProbeModels(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId": "s1",
		"models": {
			"currentModelId": "gemini-4-neon-medium",
			"availableModels": [
				{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
				{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
				{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
				{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"},
				{"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}
			]
		}
	}`)
	got := parseGeminiProbeModels(raw)
	if len(got) != 3 {
		t.Fatalf("got %d models, want 3: %+v", len(got), got)
	}
	if got[0].ID != "gemini-4-neon" || got[0].Label != "Gemini 4 Neon" || !got[0].IsDefault || got[0].DefaultEffort != "medium" {
		t.Fatalf("unexpected folded model[0]: %+v", got[0])
	}
	if len(got[0].Efforts) != 3 || got[0].Efforts[0] != "low" || got[0].Efforts[1] != "medium" || got[0].Efforts[2] != "high" {
		t.Fatalf("expected canonical effort order [low medium high], got %v", got[0].Efforts)
	}
	if got[1].ID != "gemini-4-carbon" || got[1].Label != "Gemini 4 Carbon" || got[1].IsDefault || len(got[1].Efforts) != 1 || got[1].Efforts[0] != "high" {
		t.Fatalf("unexpected folded model[1]: %+v", got[1])
	}
	if got[2].ID != "gemini-2.5-pro" || got[2].Label != "Gemini 2.5 Pro" || len(got[2].Efforts) != 0 {
		t.Fatalf("unexpected non-suffixed model[2]: %+v", got[2])
	}
}

func TestProbeGeminiFakeCLI(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "agy")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "1.5.25"
  exit 0
fi
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.5.25"}}}'
      ;;
    *'"session/new"'*)
      echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-medium","availableModels":[{"modelId":"gemini-4-neon-low","name":"Gemini 4 Neon (Low)"},{"modelId":"gemini-4-neon-medium","name":"Gemini 4 Neon (Medium)"},{"modelId":"gemini-4-neon-high","name":"Gemini 4 Neon (High)"}]}}}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := probeGemini(fake, 5*time.Second)
	if res.State != runner.ProbeReady || res.Version != "1.5.25" || len(res.Models) != 1 || res.Models[0].ID != "gemini-4-neon" || len(res.Models[0].Efforts) != 3 {
		t.Fatalf("unexpected probeGemini result: %+v", res)
	}
}

func TestProbeGeminiWithHubToken(t *testing.T) {
	dir := filepath.Join(trustedTemp(t), "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "agy")
	seenPathFile := filepath.Join(dir, "seen-path")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "1.5.25"
  exit 0
fi
TOK="$HOME/.gemini/antigravity-cli/antigravity-oauth-token"
echo "$TOK" > '` + seenPathFile + `'
if [ ! -f "$TOK" ]; then
  echo "missing token file" >&2
  exit 1
fi
if ! grep -q '"access_token":"hub-gem-tok"' "$TOK" || ! grep -q '"refresh_token":""' "$TOK"; then
  echo "bad token contents" >&2
  exit 1
fi
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.5.25"}}}'
      ;;
    *'"session/new"'*)
      echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-medium","availableModels":[{"modelId":"gemini-4-neon-low","name":"Gemini 4 Neon (Low)"},{"modelId":"gemini-4-neon-medium","name":"Gemini 4 Neon (Medium)"},{"modelId":"gemini-4-neon-high","name":"Gemini 4 Neon (High)"}]}}}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var out bytes.Buffer
	credLine := `{"token":"hub-gem-tok","expiresAt":` + "1900000000000" + "}\n"
	if err := runCLI([]string{"probe", "--token-stdin", "gemini"}, strings.NewReader(credLine), &out, io.Discard); err != nil {
		t.Fatalf("runCLI probe --token-stdin gemini: %v", err)
	}
	res, err := runner.ParseProbeOutput(out.Bytes(), "gemini")
	if err != nil {
		t.Fatalf("ParseProbeOutput: %v (raw=%s)", err, out.String())
	}
	if res.State != runner.ProbeReady || len(res.Models) != 1 || res.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Verify temporary token file was removed after probe completed.
	rawPath, err := os.ReadFile(seenPathFile)
	if err != nil {
		t.Fatalf("read seen-path: %v", err)
	}
	tokPath := strings.TrimSpace(string(rawPath))
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp token file %s to be deleted, stat err=%v", tokPath, err)
	}
}
