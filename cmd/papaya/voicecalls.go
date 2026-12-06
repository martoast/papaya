package main

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/martoast/papaya/internal/config"
)

// voiceCallsCommand is `papaya voice-calls <on|off> <login> <machine>`: the
// hub host's operator turns Conductor calls on or off for a person on one of
// Papaya's machines (a computer that runs agents), over the private operator
// socket. A phone or any computer that is not a Papaya machine needs nothing.
func voiceCallsCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 3 || (args[0] != "on" && args[0] != "off") {
		fmt.Fprintln(stderr, "usage: papaya voice-calls <on|off> <login> <machine>")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration invalid:\n%v\n", err)
		return 1
	}
	return runVoiceCalls(operatorSocketPath(cfg.StateDir), args, stdout, stderr)
}

func runVoiceCalls(sockPath string, args []string, stdout, stderr io.Writer) int {
	client := operatorHTTPClient(sockPath)
	body := map[string]any{"login": args[1], "machine": args[2], "on": args[0] == "on"}
	status, out, err := operatorCall(context.Background(), client, http.MethodPut, "/operator/voice/devices", body)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if status != http.StatusNoContent {
		fmt.Fprintf(stderr, "papaya voice-calls: %s\n", operatorErrorText(status, out))
		return 1
	}
	fmt.Fprintf(stdout, "Conductor calls %s on %s\n", args[0], args[2])
	return 0
}
