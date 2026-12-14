package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/config"
	"github.com/martoast/papaya/internal/httpapi"
)

const operatorSocketName = "operator.sock"

func operatorSocketPath(stateDir string) string {
	return filepath.Join(stateDir, operatorSocketName)
}

// startOperatorSocket exposes srv.OperatorHandler() on a private 0600 Unix
// domain socket in stateDir so `papaya accounts ...` talks to the running hub
// without touching the vault file directly.
func startOperatorSocket(stateDir string, api *httpapi.Server) (func(), error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	sockPath := operatorSocketPath(stateDir)
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("operator socket %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("operator socket chmod: %w", err)
	}
	srv := &http.Server{
		Handler:           api.OperatorHandler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
		_ = os.Remove(sockPath)
	}, nil
}

func operatorHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

// accountsCommand implements `papaya accounts <add|list|remove>` for the hub
// host operator (and agents running `docker exec <container> papaya accounts ...`).
func accountsCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: papaya accounts <add|list|rename|remove> [flags]")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration invalid:\n%v\n", err)
		return 1
	}
	return runAccountsCommand(operatorSocketPath(cfg.StateDir), args, stdout, stderr)
}

func runAccountsCommand(sockPath string, args []string, stdout, stderr io.Writer) int {
	client := operatorHTTPClient(sockPath)
	switch args[0] {
	case "list":
		return accountsList(client, args[1:], stdout, stderr)
	case "add":
		return accountsAdd(client, args[1:], stdout, stderr)
	case "rename":
		return accountsRename(client, args[1:], stdout, stderr)
	case "remove":
		return accountsRemove(client, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "papaya accounts: unknown subcommand %q (expected add, list, rename, or remove)\n", args[0])
		return 2
	}
}

func operatorCall(ctx context.Context, client *http.Client, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://operator"+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("could not reach running papaya hub (is it running with chat + accounts enabled?): %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

func operatorErrorText(status int, body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && strings.TrimSpace(e.Error) != "" {
		return strings.TrimSpace(e.Error)
	}
	return fmt.Sprintf("hub returned HTTP %d", status)
}

func accountsList(client *http.Client, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: papaya accounts list")
		return 2
	}
	status, body, err := operatorCall(context.Background(), client, http.MethodGet, "/operator/accounts", nil)
	if err != nil {
		fmt.Fprintf(stderr, "papaya accounts list: %v\n", err)
		return 1
	}
	if status != http.StatusOK {
		fmt.Fprintf(stderr, "papaya accounts list: %s\n", operatorErrorText(status, body))
		return 1
	}
	var res struct {
		Accounts []struct {
			ID          string   `json:"id"`
			Driver      string   `json:"driver"`
			Label       string   `json:"label"`
			Identity    string   `json:"identity"`
			State       string   `json:"state"`
			AllMachines bool     `json:"allMachines"`
			Excluded    []string `json:"excluded"`
			Machines    []string `json:"machines"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		fmt.Fprintf(stderr, "papaya accounts list: unreadable response\n")
		return 1
	}
	if len(res.Accounts) == 0 {
		fmt.Fprintln(stdout, "No accounts.")
		return 0
	}
	for _, a := range res.Accounts {
		scope := "all machines"
		if a.AllMachines && len(a.Excluded) > 0 {
			scope = "all except " + strings.Join(a.Excluded, ",")
		} else if !a.AllMachines {
			if len(a.Machines) == 0 {
				scope = "no machines"
			} else {
				scope = strings.Join(a.Machines, ",")
			}
		}
		state := a.State
		if state == "" {
			state = "ok"
		}
		idPart := a.Identity
		if idPart == "" {
			idPart = "-"
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\n", a.ID, a.Driver, a.Label, idPart, state, scope)
	}
	return 0
}

func accountsAdd(client *http.Client, args []string, stdout, stderr io.Writer) int {
	return accountsAddWithStdin(client, args, os.Stdin, stdout, stderr)
}

func accountsAddWithStdin(client *http.Client, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("accounts add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	driver := fs.String("driver", "codex", "provider driver (claude, codex, or gemini)")
	label := fs.String("label", "", "name for the account (default: Claude, ChatGPT, or Gemini)")
	machine := fs.String("on", "", "machine whose browser will open the sign-in (or whose CLI token will be imported with --from-cli)")
	noOpen := fs.Bool("no-open", false, "bind the loopback listener on --on without opening a browser; print open: <url>")
	fromCLI := fs.Bool("from-cli", false, "import an existing CLI sign-in from --on instead of opening a browser")
	fromStdin := fs.Bool("from-stdin", false, "read a static account token (e.g. claude setup-token) from stdin")
	gateway := fs.String("gateway", "", `with --from-stdin and --driver claude: "openrouter" for an OpenRouter key`)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	drv := strings.TrimSpace(*driver)
	lbl := strings.TrimSpace(*label)
	if lbl == "" {
		switch drv {
		case "claude":
			lbl = "Claude"
		case "gemini":
			lbl = "Gemini"
		default:
			lbl = "ChatGPT"
		}
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	if *fromStdin {
		raw, err := io.ReadAll(io.LimitReader(stdin, 16<<10))
		if err != nil {
			fmt.Fprintf(stderr, "papaya accounts add: read stdin: %v\n", err)
			return 1
		}
		tok := strings.TrimSpace(string(raw))
		clear(raw)
		if tok == "" {
			fmt.Fprintln(stderr, "papaya accounts add: empty token on stdin")
			return 2
		}
		reqBody := map[string]string{"driver": drv, "label": lbl, "token": tok}
		if g := strings.TrimSpace(*gateway); g != "" {
			reqBody["gateway"] = g
		}
		status, body, err := operatorCall(ctx, client, http.MethodPost, "/operator/accounts/token", reqBody)
		if err != nil {
			fmt.Fprintf(stderr, "papaya accounts add: %v\n", err)
			return 1
		}
		if status != http.StatusOK {
			fmt.Fprintf(stderr, "papaya accounts add: %s\n", operatorErrorText(status, body))
			return 1
		}
		var acct struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			Identity string `json:"identity"`
		}
		if err := json.Unmarshal(body, &acct); err != nil || acct.ID == "" {
			fmt.Fprintln(stderr, "papaya accounts add: unreadable response from hub")
			return 1
		}
		if acct.Identity != "" {
			fmt.Fprintf(stdout, "added %s (%s, %s); every machine can use it\n", acct.ID, acct.Label, acct.Identity)
		} else {
			fmt.Fprintf(stdout, "added %s (%s); every machine can use it\n", acct.ID, acct.Label)
		}
		return 0
	}

	if strings.TrimSpace(*machine) == "" {
		fmt.Fprintln(stderr, "papaya accounts add: --on <machine> is required")
		return 2
	}

	if *fromCLI {
		status, body, err := operatorCall(ctx, client, http.MethodPost, "/operator/accounts/import", map[string]string{
			"driver":  drv,
			"label":   lbl,
			"machine": strings.TrimSpace(*machine),
		})
		if err != nil {
			fmt.Fprintf(stderr, "papaya accounts add: %v\n", err)
			return 1
		}
		if status != http.StatusOK {
			fmt.Fprintf(stderr, "papaya accounts add: %s\n", operatorErrorText(status, body))
			return 1
		}
		var acct struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			Identity string `json:"identity"`
		}
		if err := json.Unmarshal(body, &acct); err != nil || acct.ID == "" {
			fmt.Fprintln(stderr, "papaya accounts add: unreadable response from hub")
			return 1
		}
		if acct.Identity != "" {
			fmt.Fprintf(stdout, "added %s (%s, %s); every machine can use it\n", acct.ID, acct.Label, acct.Identity)
		} else {
			fmt.Fprintf(stdout, "added %s (%s); every machine can use it\n", acct.ID, acct.Label)
		}
		return 0
	}

	status, body, err := operatorCall(ctx, client, http.MethodPost, "/operator/accounts/signin", map[string]any{
		"driver":  drv,
		"label":   lbl,
		"machine": strings.TrimSpace(*machine),
		"noOpen":  *noOpen,
	})
	if err != nil {
		fmt.Fprintf(stderr, "papaya accounts add: %v\n", err)
		return 1
	}
	if status != http.StatusOK {
		fmt.Fprintf(stderr, "papaya accounts add: %s\n", operatorErrorText(status, body))
		return 1
	}
	var started struct {
		Attempt   string `json:"attempt"`
		Machine   string `json:"machine"`
		URL       string `json:"url"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	if err := json.Unmarshal(body, &started); err != nil || started.Attempt == "" {
		fmt.Fprintln(stderr, "papaya accounts add: unreadable response from hub")
		return 1
	}

	if *noOpen {
		if started.URL != "" {
			fmt.Fprintf(stdout, "open: %s\n", started.URL)
		}
		fmt.Fprintf(stdout, "listening on %s; waiting for Continue (%s left)\n", started.Machine, formatRemaining(started.ExpiresAt))
	} else {
		fmt.Fprintf(stdout, "opened on %s; waiting for Continue (%s left)\n", started.Machine, formatRemaining(started.ExpiresAt))
	}

	cancelRemote := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _, _ = operatorCall(cctx, client, http.MethodDelete, "/operator/accounts/signin/"+url.PathEscape(started.Attempt), nil)
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			cancelRemote()
			fmt.Fprintln(stderr, "papaya accounts add: cancelled")
			return 1
		case <-ticker.C:
			pstatus, pbody, perr := operatorCall(ctx, client, http.MethodGet, "/operator/accounts/signin/"+url.PathEscape(started.Attempt), nil)
			if perr != nil {
				if errors.Is(ctx.Err(), context.Canceled) {
					cancelRemote()
					fmt.Fprintln(stderr, "papaya accounts add: cancelled")
					return 1
				}
				fmt.Fprintf(stderr, "papaya accounts add: %v\n", perr)
				return 1
			}
			if pstatus != http.StatusOK {
				fmt.Fprintf(stderr, "papaya accounts add: %s\n", operatorErrorText(pstatus, pbody))
				return 1
			}
			var polled struct {
				Status  string `json:"status"`
				Error   string `json:"error"`
				Account *struct {
					ID       string `json:"id"`
					Label    string `json:"label"`
					Identity string `json:"identity"`
				} `json:"account"`
			}
			if err := json.Unmarshal(pbody, &polled); err != nil {
				fmt.Fprintln(stderr, "papaya accounts add: unreadable poll response")
				return 1
			}
			switch polled.Status {
			case "waiting":
				continue
			case "done":
				if polled.Account != nil {
					if polled.Account.Identity != "" {
						fmt.Fprintf(stdout, "added %s (%s, %s); every machine can use it\n", polled.Account.ID, polled.Account.Label, polled.Account.Identity)
					} else {
						fmt.Fprintf(stdout, "added %s (%s); every machine can use it\n", polled.Account.ID, polled.Account.Label)
					}
				} else {
					fmt.Fprintln(stdout, "added; every machine can use it")
				}
				return 0
			case "expired":
				fmt.Fprintln(stderr, "papaya accounts add: sign-in expired before it was finished")
				return 1
			default:
				msg := strings.TrimSpace(polled.Error)
				if msg == "" {
					msg = "sign-in failed"
				}
				fmt.Fprintf(stderr, "papaya accounts add: %s\n", msg)
				return 1
			}
		}
	}
}

func accountsRemove(client *http.Client, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		fmt.Fprintln(stderr, "usage: papaya accounts remove <id>")
		return 2
	}
	id := strings.TrimSpace(args[0])
	status, body, err := operatorCall(context.Background(), client, http.MethodDelete, "/operator/accounts/"+url.PathEscape(id), nil)
	if err != nil {
		fmt.Fprintf(stderr, "papaya accounts remove: %v\n", err)
		return 1
	}
	if status != http.StatusOK {
		fmt.Fprintf(stderr, "papaya accounts remove: %s\n", operatorErrorText(status, body))
		return 1
	}
	var res struct {
		Stopping int    `json:"stopping"`
		Note     string `json:"note"`
	}
	_ = json.Unmarshal(body, &res)
	if res.Stopping > 0 {
		fmt.Fprintf(stdout, "removed %s (stopping %d chat(s)). %s\n", id, res.Stopping, res.Note)
	} else {
		fmt.Fprintf(stdout, "removed %s\n", id)
	}
	return 0
}

func accountsRename(client *http.Client, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		fmt.Fprintln(stderr, "usage: papaya accounts rename <id> <label>")
		return 2
	}
	id := strings.TrimSpace(args[0])
	label := strings.TrimSpace(args[1])
	status, body, err := operatorCall(context.Background(), client, http.MethodPatch, "/operator/accounts/"+url.PathEscape(id), map[string]string{
		"label": label,
	})
	if err != nil {
		fmt.Fprintf(stderr, "papaya accounts rename: %v\n", err)
		return 1
	}
	if status != http.StatusOK {
		fmt.Fprintf(stderr, "papaya accounts rename: %s\n", operatorErrorText(status, body))
		return 1
	}
	fmt.Fprintf(stdout, "renamed %s to %s\n", id, label)
	return 0
}

func formatRemaining(expiresAtMs int64) string {
	rem := time.Until(time.UnixMilli(expiresAtMs))
	if rem < 0 {
		rem = 0
	}
	secs := int(rem.Round(time.Second).Seconds())
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}
