package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// papaya-share <file> [caption]: show the person a picture or video in the
// agent's own chat (proof of work). It is `papaya-runner share`, on the
// agent's PATH as papaya-share (shareShim). It checks the file here for a
// quick, clear refusal, then calls the hub's share_file tool through this
// runner (the same bridge as `papaya-runner mcp`, authenticated as the
// running agent); the hub fetches the file itself and checks it again.

// shareTypes are the types a shared file may be (the hub's allowlist).
var shareTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "video/mp4": true}

const (
	shareMaxBytes = 50 << 20
	shareTimeout  = 5 * time.Minute
	shareUsage    = "usage: papaya-share <file> [caption]  (PNG, JPEG, GIF or MP4, at most 50 MB)"
)

func cmdShare(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		return errors.New(shareUsage)
	}
	p, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	// A link is shared as the file it names: the hub never follows one.
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return fmt.Errorf("cannot read %s: %w", args[0], err)
	}
	caption := strings.TrimSpace(strings.Join(args[1:], " "))
	if err := checkShareFile(p); err != nil {
		return err
	}
	sock, token, proc := os.Getenv("PAPAYA_MCP_SOCK"), os.Getenv("PAPAYA_MCP_TOKEN"), os.Getenv("PAPAYA_MCP_PROC")
	if sock == "" || token == "" || proc == "" {
		return errors.New("papaya-share works only inside a Papaya chat (no PAPAYA_MCP_* in the environment)")
	}
	text, err := callShare(sock, token, proc, p, caption)
	if err != nil {
		return err
	}
	var r struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if json.Unmarshal([]byte(text), &r) != nil || r.Name == "" {
		r.Name = filepath.Base(p)
	}
	fmt.Fprintf(stdout, "shared: %s (shown in the chat)\n", r.Name)
	return nil
}

// checkShareFile: a regular file, not empty, at most 50 MB, of an allowed type.
func checkShareFile(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", p, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	switch {
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", p)
	case fi.Size() == 0:
		return fmt.Errorf("%s is empty", p)
	case fi.Size() > shareMaxBytes:
		return fmt.Errorf("%s is %.1f MB; at most 50 MB can be shared", p, float64(fi.Size())/(1<<20))
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	if t := http.DetectContentType(head[:n]); !shareTypes[t] {
		return fmt.Errorf("%s is %s; only PNG, JPEG, GIF and MP4 can be shared", p, t)
	}
	return nil
}

// callShare calls share_file over the runner's socket and returns the tool's
// text, or its refusal as an error.
func callShare(sock, token, proc, path, caption string) (string, error) {
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return "", fmt.Errorf("connect to the runner: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(shareTimeout))
	if err := writeFrame(conn, sockHello{Kind: "mcp", Token: token, Proc: proc}); err != nil {
		return "", err
	}
	args := map[string]any{"path": path}
	if caption != "" {
		args["caption"] = caption
	}
	if err := writeFrame(conn, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "share_file", "arguments": args}}); err != nil {
		return "", err
	}
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return "", fmt.Errorf("no answer from the hub: %w", err)
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Result *struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		if m.Error != nil {
			return "", errors.New(m.Error.Message)
		}
		if string(m.ID) != "1" || m.Result == nil {
			continue
		}
		text := ""
		if len(m.Result.Content) > 0 {
			text = m.Result.Content[0].Text
		}
		if m.Result.IsError {
			return "", errors.New(text)
		}
		return text, nil
	}
}

// shareShim writes dir/papaya-share, a script that runs `exe share`, and
// returns dir, for the front of the agent's PATH.
func shareShim(threadDir, exe string) (string, error) {
	dir := filepath.Join(threadDir, "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	script := "#!/bin/sh\n# Papaya: show the person a picture or video in this chat.\nexec " + shQuote(exe) + " share \"$@\"\n"
	tmp := filepath.Join(dir, ".papaya-share.tmp")
	if err := os.WriteFile(tmp, []byte(script), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "papaya-share")); err != nil {
		return "", err
	}
	return dir, nil
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
