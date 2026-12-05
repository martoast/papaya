package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

func TestCmdSignInHappyPath(t *testing.T) {
	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()

	openedCh := make(chan string, 1)
	openBrowserFn = func(targetURL string) runner.SignInOpened {
		openedCh <- targetURL
		return runner.SignInOpened{Opened: true}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- cmdSignIn(nil, inR, outW)
	}()

	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("expected ready line, got EOF (err=%v)", sc.Err())
	}
	var ready runner.SignInReady
	if err := json.Unmarshal(sc.Bytes(), &ready); err != nil {
		t.Fatalf("unmarshal ready: %v", err)
	}
	if !ready.Ready || ready.Port < 1024 {
		t.Fatalf("unexpected ready: %+v", ready)
	}

	authURL := fmt.Sprintf("https://auth.example/authorize?state=goodstate123&redirect_uri=http://127.0.0.1:%d/auth/callback", ready.Port)
	reqBytes, _ := json.Marshal(runner.SignInRequest{URL: authURL, TTLSec: 30})
	if _, err := inW.Write(append(reqBytes, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}

	if !sc.Scan() {
		t.Fatalf("expected opened line, got EOF (err=%v)", sc.Err())
	}
	var opened runner.SignInOpened
	if err := json.Unmarshal(sc.Bytes(), &opened); err != nil {
		t.Fatalf("unmarshal opened: %v", err)
	}
	if !opened.Opened {
		t.Fatalf("expected opened=true, got %+v", opened)
	}
	if got := <-openedCh; got != authURL {
		t.Fatalf("openBrowser got %q, want %q", got, authURL)
	}

	// Wrong state must be rejected with 400 and keep the listener alive.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=wrong&code=bad", ready.Port))
	if err != nil {
		t.Fatalf("wrong-state GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong-state status = %d, want 400", resp.StatusCode)
	}

	// Matching state succeeds, returns clean HTML without echoing code/state.
	secretCode := "secret_code_xyz999"
	resp, err = http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=goodstate123&code=%s&client_id=oaiapp_1", ready.Port, secretCode))
	if err != nil {
		t.Fatalf("good-state GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("good-state status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if strings.Contains(string(body), secretCode) || strings.Contains(string(body), "goodstate123") {
		t.Fatalf("HTML response must not echo code or state: %s", string(body))
	}
	if !strings.Contains(string(body), "close this tab") {
		t.Fatalf("HTML response missing close hint: %s", string(body))
	}

	if !sc.Scan() {
		t.Fatalf("expected callback line, got EOF (err=%v)", sc.Err())
	}
	var cb runner.SignInCallback
	if err := json.Unmarshal(sc.Bytes(), &cb); err != nil {
		t.Fatalf("unmarshal callback: %v", err)
	}
	wantPrefix := fmt.Sprintf("http://127.0.0.1:%d/auth/callback?", ready.Port)
	if !strings.HasPrefix(cb.Callback, wantPrefix) || !strings.Contains(cb.Callback, "code="+secretCode) {
		t.Fatalf("unexpected callback URL: %q", cb.Callback)
	}

	if err := <-done; err != nil {
		t.Fatalf("cmdSignIn returned error: %v", err)
	}

	// Listener must be closed after one-shot completion.
	if resp2, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=goodstate123", ready.Port)); err == nil {
		resp2.Body.Close()
		t.Fatalf("expected listener to be closed, got status %d", resp2.StatusCode)
	}
}

func TestCmdSignInOpenFailureClosesListener(t *testing.T) {
	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()
	openBrowserFn = func(string) runner.SignInOpened {
		return runner.SignInOpened{Opened: false, Reason: runner.SignInReasonNoGUISession, Error: "no GUI"}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- cmdSignIn(nil, inR, outW)
	}()

	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("expected ready line")
	}
	var ready runner.SignInReady
	_ = json.Unmarshal(sc.Bytes(), &ready)

	reqBytes, _ := json.Marshal(runner.SignInRequest{URL: "https://auth.example/authorize?state=s1", TTLSec: 10})
	_, _ = inW.Write(append(reqBytes, '\n'))

	if !sc.Scan() {
		t.Fatalf("expected opened line")
	}
	var opened runner.SignInOpened
	_ = json.Unmarshal(sc.Bytes(), &opened)
	if opened.Opened || opened.Reason != runner.SignInReasonNoGUISession {
		t.Fatalf("unexpected opened: %+v", opened)
	}

	if err := <-done; err != nil {
		t.Fatalf("cmdSignIn returned error: %v", err)
	}
	if resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=s1", ready.Port)); err == nil {
		resp.Body.Close()
		t.Fatalf("listener should be closed after open failure")
	}
}

func TestCmdSignInCancelOnStdinEOF(t *testing.T) {
	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()
	openBrowserFn = func(string) runner.SignInOpened {
		return runner.SignInOpened{Opened: true}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer outR.Close()

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- cmdSignIn(nil, inR, outW)
	}()

	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("expected ready line")
	}
	var ready runner.SignInReady
	_ = json.Unmarshal(sc.Bytes(), &ready)

	reqBytes, _ := json.Marshal(runner.SignInRequest{URL: "https://auth.example/authorize?state=s2", TTLSec: 60})
	_, _ = inW.Write(append(reqBytes, '\n'))

	if !sc.Scan() {
		t.Fatalf("expected opened line")
	}

	// Closing stdin cancels immediately.
	_ = inW.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cmdSignIn error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("cmdSignIn did not exit after stdin EOF")
	}

	if resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=s2", ready.Port)); err == nil {
		resp.Body.Close()
		t.Fatalf("listener should be closed after stdin EOF")
	}
}

func TestCmdSignInTimeout(t *testing.T) {
	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()
	openBrowserFn = func(string) runner.SignInOpened {
		return runner.SignInOpened{Opened: true}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- cmdSignIn(nil, inR, outW)
	}()

	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("expected ready line")
	}
	reqBytes, _ := json.Marshal(runner.SignInRequest{URL: "https://auth.example/authorize?state=s3", TTLSec: 1})
	_, _ = inW.Write(append(reqBytes, '\n'))

	if !sc.Scan() {
		t.Fatalf("expected opened line")
	}
	if !sc.Scan() {
		t.Fatalf("expected timeout callback line")
	}
	var cb runner.SignInCallback
	if err := json.Unmarshal(sc.Bytes(), &cb); err != nil {
		t.Fatalf("unmarshal callback: %v", err)
	}
	if cb.Error == "" || cb.Callback != "" {
		t.Fatalf("expected timeout error, got %+v", cb)
	}
	if err := <-done; err != nil {
		t.Fatalf("cmdSignIn error: %v", err)
	}
}

func TestLinuxDesktopEnv(t *testing.T) {
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "wayland-1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "wayland-1.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "bus"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	sigDir := filepath.Join(tmp, "hypr", "abc123_sig")
	if err := os.MkdirAll(sigDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sigDir, ".socket.sock"), nil, 0600); err != nil {
		t.Fatal(err)
	}

	got := linuxDesktopEnv([]string{"XDG_RUNTIME_DIR=" + tmp}, -1)
	envMap := map[string]string{}
	for _, kv := range got {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["WAYLAND_DISPLAY"] != "wayland-1" {
		t.Fatalf("WAYLAND_DISPLAY = %q, want wayland-1", envMap["WAYLAND_DISPLAY"])
	}
	if envMap["HYPRLAND_INSTANCE_SIGNATURE"] != "abc123_sig" {
		t.Fatalf("HYPRLAND_INSTANCE_SIGNATURE = %q, want abc123_sig", envMap["HYPRLAND_INSTANCE_SIGNATURE"])
	}
	if envMap["DBUS_SESSION_BUS_ADDRESS"] != "unix:path="+filepath.Join(tmp, "bus") {
		t.Fatalf("DBUS_SESSION_BUS_ADDRESS = %q", envMap["DBUS_SESSION_BUS_ADDRESS"])
	}
	if _, ok := envMap["DISPLAY"]; ok {
		t.Fatalf("should not set DISPLAY when WAYLAND_DISPLAY is found")
	}

	// Fallback to DISPLAY=:0 when no Wayland socket exists.
	gotFallback := linuxDesktopEnv([]string{"XDG_RUNTIME_DIR=" + t.TempDir()}, -1)
	hasDisplay := false
	for _, kv := range gotFallback {
		if kv == "DISPLAY=:0" {
			hasDisplay = true
		}
	}
	if !hasDisplay {
		t.Fatalf("expected DISPLAY=:0 fallback, got %v", gotFallback)
	}
}

func TestCmdSignInNoOpenAndHTTPSOnly(t *testing.T) {
	// http:// must be rejected by validateSignInURL.
	if _, err := validateSignInURL("http://auth.example/authorize?state=s1"); err == nil {
		t.Fatalf("expected http:// URL to be rejected")
	}

	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()
	openCalled := false
	openBrowserFn = func(string) runner.SignInOpened {
		openCalled = true
		return runner.SignInOpened{Opened: true}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- cmdSignIn(nil, inR, outW)
	}()

	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("expected ready line")
	}
	var ready runner.SignInReady
	_ = json.Unmarshal(sc.Bytes(), &ready)

	reqBytes, _ := json.Marshal(runner.SignInRequest{
		URL:    fmt.Sprintf("https://auth.example/authorize?state=noopen1&redirect_uri=http://127.0.0.1:%d/auth/callback", ready.Port),
		TTLSec: 15,
		NoOpen: true,
	})
	_, _ = inW.Write(append(reqBytes, '\n'))

	if !sc.Scan() {
		t.Fatalf("expected opened line")
	}
	var opened runner.SignInOpened
	_ = json.Unmarshal(sc.Bytes(), &opened)
	if !opened.Opened {
		t.Fatalf("expected opened=true with NoOpen, got %+v", opened)
	}
	if openCalled {
		t.Fatalf("openBrowserFn must not be called when NoOpen is true")
	}

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?state=noopen1&code=c1&client_id=oaiapp_1", ready.Port))
	if err != nil {
		t.Fatalf("callback GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	if !sc.Scan() {
		t.Fatalf("expected callback line")
	}
	var cb runner.SignInCallback
	_ = json.Unmarshal(sc.Bytes(), &cb)
	if !strings.Contains(cb.Callback, "code=c1") {
		t.Fatalf("unexpected callback: %+v", cb)
	}
	if err := <-done; err != nil {
		t.Fatalf("cmdSignIn error: %v", err)
	}
}
