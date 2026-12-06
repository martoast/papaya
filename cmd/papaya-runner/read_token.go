package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/martoast/papaya/internal/runner"
)

const readTokenMaxBytes = 16 << 10

// cmdReadToken reads a local CLI's stored sign-in token file on this machine
// and writes its raw JSON to stdout for the hub to import into its vault.
// Nothing is logged or passed through argv.
func cmdReadToken(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: papaya-runner read-token <driver>")
	}
	driver := args[0]
	var relPath string
	switch driver {
	case runner.DriverGemini:
		relPath = filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token")
	default:
		return fmt.Errorf("read-token does not support driver %q", driver)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return errors.New("cannot determine home directory")
	}
	path := filepath.Join(home, relPath)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("no %s sign-in file found at ~/%s", driver, relPath)
		}
		return fmt.Errorf("cannot stat %s sign-in file", driver)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s sign-in path is not a regular file", driver)
	}
	if fi.Size() > readTokenMaxBytes {
		return fmt.Errorf("%s sign-in file is larger than %d bytes", driver, readTokenMaxBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s sign-in file", driver)
	}
	defer wipe(data)
	if len(data) > readTokenMaxBytes {
		return fmt.Errorf("%s sign-in file is larger than %d bytes", driver, readTokenMaxBytes)
	}
	_, err = stdout.Write(data)
	return err
}
