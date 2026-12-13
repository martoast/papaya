package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// pngHead is enough of a PNG for the type check.
var pngHead = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)

// fakeRunnerSock answers one share_file call on a unix socket the way the
// runner relays the hub's answer, and records what it was sent.
func fakeRunnerSock(t *testing.T, answer string) (string, chan []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pshare")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "runner.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	got := make(chan []string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		hello, _ := r.ReadString('\n')
		call, _ := r.ReadString('\n')
		got <- []string{hello, call}
		_, _ = c.Write([]byte(answer + "\n"))
	}()
	return sock, got
}

func TestShareSendsTheCallAndSaysWhatWasShared(t *testing.T) {
	file := filepath.Join(t.TempDir(), "shot.png")
	require.NoError(t, os.WriteFile(file, pngHead, 0o600))
	sock, got := fakeRunnerSock(t, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"name\":\"shot.png\",\"kind\":\"image\",\"size\":40}"}],"isError":false}}`)
	t.Setenv("PAPAYA_MCP_SOCK", sock)
	t.Setenv("PAPAYA_MCP_TOKEN", "tok")
	t.Setenv("PAPAYA_MCP_PROC", "p1")
	var out bytes.Buffer
	require.NoError(t, cmdShare([]string{file, "the", "login page"}, &out))
	require.Equal(t, "shared: shot.png (shown in the chat)\n", out.String())
	sent := <-got
	var hello sockHello
	require.NoError(t, json.Unmarshal([]byte(sent[0]), &hello))
	require.Equal(t, sockHello{Kind: "mcp", Token: "tok", Proc: "p1"}, hello)
	var call struct {
		Method string `json:"method"`
		Params struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		} `json:"params"`
	}
	require.NoError(t, json.Unmarshal([]byte(sent[1]), &call))
	require.Equal(t, "tools/call", call.Method)
	require.Equal(t, "share_file", call.Params.Name)
	real, _ := filepath.EvalSymlinks(file)
	require.Equal(t, map[string]string{"path": real, "caption": "the login page"}, call.Params.Arguments)
}

func TestShareReportsTheHubsRefusal(t *testing.T) {
	file := filepath.Join(t.TempDir(), "shot.png")
	require.NoError(t, os.WriteFile(file, pngHead, 0o600))
	sock, _ := fakeRunnerSock(t, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"this chat's agent is not running"}],"isError":true}}`)
	t.Setenv("PAPAYA_MCP_SOCK", sock)
	t.Setenv("PAPAYA_MCP_TOKEN", "tok")
	t.Setenv("PAPAYA_MCP_PROC", "p1")
	err := cmdShare([]string{file}, &bytes.Buffer{})
	require.EqualError(t, err, "this chat's agent is not running")
}

func TestShareRefusesBeforeCallingTheHub(t *testing.T) {
	dir := t.TempDir()
	html := filepath.Join(dir, "page.png")
	require.NoError(t, os.WriteFile(html, []byte("<html><script>x</script></html>"), 0o600))
	empty := filepath.Join(dir, "empty.png")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	big := filepath.Join(dir, "big.mp4")
	f, err := os.Create(big)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(shareMaxBytes+1))
	f.Close()
	t.Setenv("PAPAYA_MCP_SOCK", filepath.Join(dir, "no.sock"))
	t.Setenv("PAPAYA_MCP_TOKEN", "tok")
	t.Setenv("PAPAYA_MCP_PROC", "p1")
	for file, want := range map[string]string{
		html: "only PNG, JPEG, GIF, MP4 and audio", empty: "is empty", big: "at most 50 MB", dir: "not a regular file",
		filepath.Join(dir, "missing.png"): "cannot read",
	} {
		err := cmdShare([]string{file}, &bytes.Buffer{})
		require.Errorf(t, err, "%s", file)
		require.Containsf(t, err.Error(), want, "%s", file)
	}
	require.ErrorContains(t, cmdShare(nil, &bytes.Buffer{}), "usage: papaya-share")
}

// The shim on the agent's PATH runs `<runner> share <args>`, quoting the
// runner's path for the shell.
func TestShareShim(t *testing.T) {
	td := t.TempDir()
	exeDir := filepath.Join(td, "it's here")
	require.NoError(t, os.MkdirAll(exeDir, 0o700))
	exe := filepath.Join(exeDir, "papaya-runner")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s|' \"$@\"\n"), 0o700))
	dir, err := shareShim(filepath.Join(td, "thread"), exe)
	require.NoError(t, err)
	out, err := exec.Command(filepath.Join(dir, "papaya-share"), "/tmp/a b.png", "a caption").Output()
	require.NoError(t, err)
	require.Equal(t, "share|/tmp/a b.png|a caption|", string(out))
	fi, err := os.Stat(filepath.Join(dir, "papaya-share"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	require.False(t, strings.Contains(dir, ".."))
}
