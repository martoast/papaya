package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	signInMaxReqBytes     = 16 << 10
	signInReqReadTimeout  = 30 * time.Second
	signInDefaultTTL      = 10 * time.Minute
	signInMaxTTL          = 10 * time.Minute
	signInShutdownGrace   = 500 * time.Millisecond
	signInDoneHTML        = `<!doctype html><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Papaya sign-in</title><style>body{font-family:system-ui,-apple-system,sans-serif;display:grid;place-items:center;min-height:100vh;margin:0;background:#111;color:#eee}main{text-align:center;padding:2rem}h1{font-size:1.25rem;margin:0 0 .5rem}p{color:#aaa;margin:0}</style><main><h1>Done</h1><p>You can close this tab.</p></main>`
	signInMismatchMessage = "That sign-in does not match; close this tab.\n"
)

// openBrowserFn is overridden in unit tests.
var openBrowserFn = openBrowser

func cmdSignIn(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: papaya-runner signin")
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = writeFrame(stdout, runner.SignInReady{Ready: false, Error: "could not bind loopback listener"})
		return nil
	}
	defer ln.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	if err := writeFrame(stdout, runner.SignInReady{Ready: true, Port: port}); err != nil {
		return err
	}

	br := bufio.NewReaderSize(stdin, signInMaxReqBytes)
	reqLine, err := readLineWithTimeout(br, signInMaxReqBytes, signInReqReadTimeout)
	if err != nil {
		return nil
	}

	var req runner.SignInRequest
	if err := json.Unmarshal(reqLine, &req); err != nil {
		_ = writeFrame(stdout, runner.SignInOpened{Opened: false, Reason: runner.SignInReasonOpenFailed, Error: "invalid sign-in request"})
		return nil
	}
	expectedState, err := validateSignInURL(req.URL)
	if err != nil {
		_ = writeFrame(stdout, runner.SignInOpened{Opened: false, Reason: runner.SignInReasonOpenFailed, Error: err.Error()})
		return nil
	}

	ttl := signInDefaultTTL
	if req.TTLSec > 0 {
		d := time.Duration(req.TTLSec) * time.Second
		if d > signInMaxTTL {
			d = signInMaxTTL
		}
		ttl = d
	}

	stdinClosed := make(chan struct{})
	go func() {
		defer close(stdinClosed)
		_, _ = io.Copy(io.Discard, br)
	}()

	callbackCh := make(chan string, 1)
	var captureOnce sync.Once

	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Query().Get("state") != expectedState {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, signInMismatchMessage)
			return
		}
		cbURL := fmt.Sprintf("http://127.0.0.1:%d/auth/callback?%s", port, r.URL.RawQuery)
		captured := false
		captureOnce.Do(func() {
			callbackCh <- cbURL
			captured = true
		})
		if !captured {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, "Sign-in already completed; close this tab.\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, signInDoneHTML)
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()

	var opened runner.SignInOpened
	if req.NoOpen {
		opened = runner.SignInOpened{Opened: true}
	} else {
		opened = openBrowserFn(req.URL)
	}
	if err := writeFrame(stdout, opened); err != nil {
		_ = srv.Close()
		return err
	}
	if !opened.Opened {
		_ = srv.Close()
		return nil
	}

	timer := time.NewTimer(ttl)
	defer timer.Stop()

	select {
	case cb := <-callbackCh:
		shutCtx, cancel := context.WithTimeout(context.Background(), signInShutdownGrace)
		_ = srv.Shutdown(shutCtx)
		cancel()
		return writeFrame(stdout, runner.SignInCallback{Callback: cb})
	case <-timer.C:
		_ = srv.Close()
		return writeFrame(stdout, runner.SignInCallback{Error: "timed out waiting for sign-in"})
	case <-stdinClosed:
		_ = srv.Close()
		return nil
	}
}

func validateSignInURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("sign-in URL must use https")
	}
	state := u.Query().Get("state")
	if state == "" {
		return "", errors.New("sign-in URL is missing state")
	}
	return state, nil
}

func readLineWithTimeout(br *bufio.Reader, maxBytes int, timeout time.Duration) ([]byte, error) {
	type res struct {
		line []byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			ch <- res{err: errors.New("request line too large")}
			return
		}
		if err != nil && !errors.Is(err, io.EOF) {
			ch <- res{err: err}
			return
		}
		if len(b) == 0 {
			ch <- res{err: io.EOF}
			return
		}
		if len(b) > maxBytes {
			ch <- res{err: errors.New("request line too large")}
			return
		}
		cp := make([]byte, len(b))
		copy(cp, b)
		ch <- res{line: cp}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.line, r.err
	case <-timer.C:
		return nil, errors.New("timed out waiting for sign-in request")
	}
}

func openBrowser(targetURL string) runner.SignInOpened {
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "open", targetURL)
		if err := cmd.Run(); err != nil {
			return runner.SignInOpened{
				Opened: false,
				Reason: runner.SignInReasonNoGUISession,
				Error:  "could not open browser (no active desktop session)",
			}
		}
		return runner.SignInOpened{Opened: true}

	case "linux":
		cmd := exec.Command("xdg-open", targetURL)
		cmd.Env = linuxDesktopEnv(os.Environ(), os.Getuid())
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		if err := cmd.Start(); err != nil {
			return runner.SignInOpened{
				Opened: false,
				Reason: runner.SignInReasonOpenFailed,
				Error:  "could not launch xdg-open",
			}
		}
		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
		}()
		select {
		case err := <-done:
			if err != nil {
				return runner.SignInOpened{
					Opened: false,
					Reason: runner.SignInReasonOpenFailed,
					Error:  "xdg-open could not open a browser",
				}
			}
			return runner.SignInOpened{Opened: true}
		case <-time.After(500 * time.Millisecond):
			// xdg-open is still running (e.g. spawned a browser process); hand-off succeeded.
			return runner.SignInOpened{Opened: true}
		}

	default:
		return runner.SignInOpened{
			Opened: false,
			Reason: runner.SignInReasonOpenFailed,
			Error:  "opening a browser is not supported on this OS",
		}
	}
}

// linuxDesktopEnv augments a non-interactive SSH environment with desktop
// session variables (Wayland/Hyprland/D-Bus, falling back to DISPLAY=:0) so
// xdg-open hands the URL to the person's running browser.
func linuxDesktopEnv(base []string, uid int) []string {
	env := make([]string, len(base))
	copy(env, base)
	has := func(key string) bool {
		prefix := key + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) && len(kv) > len(prefix) {
				return true
			}
		}
		return false
	}
	get := func(key string) string {
		prefix := key + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				return strings.TrimPrefix(kv, prefix)
			}
		}
		return ""
	}

	runtimeDir := get("XDG_RUNTIME_DIR")
	if runtimeDir == "" && uid >= 0 {
		cand := fmt.Sprintf("/run/user/%d", uid)
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			runtimeDir = cand
			env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
		}
	}

	if runtimeDir != "" {
		if !has("WAYLAND_DISPLAY") {
			if entries, err := os.ReadDir(runtimeDir); err == nil {
				var cands []string
				for _, e := range entries {
					name := e.Name()
					if strings.HasPrefix(name, "wayland-") && !strings.HasSuffix(name, ".lock") {
						cands = append(cands, name)
					}
				}
				sort.Strings(cands)
				if len(cands) > 0 {
					env = append(env, "WAYLAND_DISPLAY="+cands[0])
				}
			}
		}
		if !has("HYPRLAND_INSTANCE_SIGNATURE") {
			hyprDir := filepath.Join(runtimeDir, "hypr")
			if entries, err := os.ReadDir(hyprDir); err == nil {
				var sigs []string
				for _, e := range entries {
					if !e.IsDir() {
						continue
					}
					if _, err := os.Stat(filepath.Join(hyprDir, e.Name(), ".socket.sock")); err == nil {
						sigs = append(sigs, e.Name())
					}
				}
				sort.Strings(sigs)
				if len(sigs) > 0 {
					env = append(env, "HYPRLAND_INSTANCE_SIGNATURE="+sigs[0])
				}
			}
		}
		if !has("DBUS_SESSION_BUS_ADDRESS") {
			bus := filepath.Join(runtimeDir, "bus")
			if _, err := os.Stat(bus); err == nil {
				env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+bus)
			}
		}
	}

	if !has("WAYLAND_DISPLAY") && !has("DISPLAY") {
		env = append(env, "DISPLAY=:0")
	}
	return env
}
