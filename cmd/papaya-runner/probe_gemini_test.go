package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
				{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
				{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"}
			]
		},
		"configOptions": [
			{"id": "thought_level", "category": "reasoning", "currentValue": "medium", "options": [{"value": "low", "name": "Low"}, {"value": "medium", "name": "Medium"}, {"value": "high", "name": "High"}]}
		]
	}`)
	got := parseGeminiProbeModels(raw)
	if len(got) != 2 {
		t.Fatalf("got %d models, want 2", len(got))
	}
	if got[0].ID != "gemini-4-neon-medium" || !got[0].IsDefault || got[0].DefaultEffort != "medium" || len(got[0].Efforts) != 3 {
		t.Fatalf("unexpected model[0]: %+v", got[0])
	}
	if got[1].ID != "gemini-4-carbon-high" || got[1].IsDefault {
		t.Fatalf("unexpected model[1]: %+v", got[1])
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
      echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-medium","availableModels":[{"modelId":"gemini-4-neon-medium","name":"Gemini 4 Neon"}]}}}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := probeGemini(fake, 5*time.Second)
	if res.State != runner.ProbeReady || res.Version != "1.5.25" || len(res.Models) != 1 || res.Models[0].ID != "gemini-4-neon-medium" {
		t.Fatalf("unexpected probeGemini result: %+v", res)
	}
}
