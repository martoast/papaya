package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// A creation refused because chat work cannot run on the machine answers
// {error, code} with the closed code machine_not_ready, its words naming the
// machine and what is wrong there.
func TestNotReadyRefusalCarriesItsCode(t *testing.T) {
	prep := &refusingPreparer{}
	f := newChatFix(t, fixOpts{prepare: prep})
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": "claude"}, "")
	require.Equal(t, http.StatusServiceUnavailable, code)
	c, msg := refusalOf(t, body)
	require.Equal(t, "machine_not_ready", c)
	require.Equal(t, "chat cannot run on box.tail0000.ts.net: no papaya-runner for linux/riscv64", msg)
}
