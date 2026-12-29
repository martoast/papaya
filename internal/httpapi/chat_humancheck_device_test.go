package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHumanCheckDevicePolicy(t *testing.T) {
	for _, anyDevice := range []bool{false, true} {
		f := newChatFix(t, fixOpts{anyDevice: anyDevice})
		f.ident.set("box", rootBox.node)
		if anyDevice {
			f.verifyAll("")
		} else {
			f.verifyAll(f.bootstrap())
		}
		// No live check: a permitted browser reaches the record lookup (404).
		// A rejected device is stopped before the lookup (403).
		for _, id := range []ident{rootBox, rootPhone, {root, "", ""}} {
			want := http.StatusNotFound
			if id.node == "" || (!anyDevice && id == rootBox) {
				want = http.StatusForbidden
			}
			code, body, _ := f.call(id, "POST", "/api/chat/humancheck/expired/pointer", map[string]any{"phase": "down", "x": 0.5, "y": 0.5}, "")
			require.Equalf(t, want, code, "anyDevice=%t id=%s %s", anyDevice, id.name, body)
		}
	}
}
