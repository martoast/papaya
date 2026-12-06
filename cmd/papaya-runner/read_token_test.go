package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGeminiCredStoreTokenFileLifecycle(t *testing.T) {
	home := t.TempDir()
	tokPath := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	st := &credStore{tokenFile: tokPath}

	exp := time.Now().Add(time.Hour).UnixMilli()
	if !st.set([]byte("ya29.test-token"), exp) {
		t.Fatalf("set failed")
	}

	fi, err := os.Stat(tokPath)
	if err != nil {
		t.Fatalf("token file missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %o, want 0600", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Token struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
		} `json:"token"`
		AuthMethod string `json:"auth_method"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal token file: %v", err)
	}
	if parsed.Token.AccessToken != "ya29.test-token" || parsed.Token.RefreshToken != "" || parsed.Token.TokenType != "Bearer" {
		t.Fatalf("unexpected token file contents: %+v", parsed)
	}

	// Revocation (clear) removes the file immediately.
	if !st.clear() {
		t.Fatalf("clear failed")
	}
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatalf("expected token file removed on clear, err=%v", err)
	}

	// Set again, then close (process exit) removes the file.
	if !st.set([]byte("ya29.second"), exp) {
		t.Fatalf("second set failed")
	}
	st.close()
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatalf("expected token file removed on close, err=%v", err)
	}
}

func TestCmdReadTokenGemini(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	dir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := `{"token":{"refresh_token":"1//test"},"auth_method":"consumer"}`
	if err := os.WriteFile(filepath.Join(dir, "antigravity-oauth-token"), []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdReadToken([]string{"gemini"}, &out); err != nil {
		t.Fatalf("cmdReadToken: %v", err)
	}
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}
