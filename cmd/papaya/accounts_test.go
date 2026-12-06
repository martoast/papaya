package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccountsCLIAddListRemove(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "operator.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /operator/accounts", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"accounts": []map[string]any{
				{"id": "acct_1", "driver": "codex", "label": "ChatGPT", "identity": "a…@example.com", "state": "ok", "allMachines": true},
			},
		})
	})
	mux.HandleFunc("POST /operator/accounts/signin", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Driver, Label, Machine string
			NoOpen                 bool
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Driver != "codex" || req.Label != "ChatGPT" || req.Machine != "ariosto" {
			http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
			return
		}
		resp := map[string]any{
			"attempt":   "att_1",
			"mode":      "machine",
			"machine":   "ariosto",
			"expiresAt": time.Now().Add(10 * time.Minute).UnixMilli(),
		}
		if req.NoOpen {
			resp["url"] = "https://auth.openai.com/api/accounts/authorize?state=s1"
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("GET /operator/accounts/signin/{attempt}", func(w http.ResponseWriter, r *http.Request) {
		if polls.Add(1) == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "waiting", "machine": "ariosto"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "done",
			"account": map[string]any{
				"id": "acct_1", "label": "ChatGPT", "identity": "a…@example.com",
			},
		})
	})
	mux.HandleFunc("POST /operator/accounts/import", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Driver, Label, Machine string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Driver != "gemini" || req.Label != "Gemini (team)" || req.Machine != "hp" {
			http.Error(w, `{"error":"bad import request"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "acct_g1", "label": "Gemini (team)", "identity": "a…@example.com",
		})
	})
	mux.HandleFunc("DELETE /operator/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"stopping": 0})
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	// add
	var out, errBuf bytes.Buffer
	code := runAccountsCommand(sock, []string{"add", "--driver", "codex", "--label", "ChatGPT", "--on", "ariosto"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("add exit=%d stderr=%q stdout=%q", code, errBuf.String(), out.String())
	}
	if !strings.Contains(out.String(), "opened on ariosto; waiting for Continue") {
		t.Fatalf("missing opened line: %q", out.String())
	}
	if !strings.Contains(out.String(), "added acct_1 (ChatGPT, a…@example.com); every machine can use it") {
		t.Fatalf("missing added line: %q", out.String())
	}

	// add --no-open
	out.Reset()
	errBuf.Reset()
	polls.Store(0)
	code = runAccountsCommand(sock, []string{"add", "--driver", "codex", "--label", "ChatGPT", "--on", "ariosto", "--no-open"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("add --no-open exit=%d stderr=%q stdout=%q", code, errBuf.String(), out.String())
	}
	if !strings.Contains(out.String(), "open: https://auth.openai.com/api/accounts/authorize?state=s1\n") {
		t.Fatalf("missing open: URL line: %q", out.String())
	}
	if !strings.Contains(out.String(), "listening on ariosto; waiting for Continue") {
		t.Fatalf("missing listening line: %q", out.String())
	}

	// add --from-cli
	out.Reset()
	errBuf.Reset()
	code = runAccountsCommand(sock, []string{"add", "--driver", "gemini", "--label", "Gemini (team)", "--on", "hp", "--from-cli"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("add --from-cli exit=%d stderr=%q stdout=%q", code, errBuf.String(), out.String())
	}
	if !strings.Contains(out.String(), "added acct_g1 (Gemini (team), a…@example.com); every machine can use it") {
		t.Fatalf("unexpected --from-cli output: %q", out.String())
	}

	// list
	out.Reset()
	errBuf.Reset()
	code = runAccountsCommand(sock, []string{"list"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("list exit=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "acct_1\tcodex\tChatGPT\ta…@example.com\tok\tall machines") {
		t.Fatalf("unexpected list output: %q", out.String())
	}

	// remove
	out.Reset()
	errBuf.Reset()
	code = runAccountsCommand(sock, []string{"remove", "acct_1"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("remove exit=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "removed acct_1") {
		t.Fatalf("unexpected remove output: %q", out.String())
	}
}
