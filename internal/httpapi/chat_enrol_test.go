package httpapi_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// What the page relies on for device enrolment: machine-readable refusals,
// the enrol state, an immediate hello on enrolment and removal, the code's
// exact form, relabelling, and the device list.

// refusalOf decodes a refusal body and requires exactly error and code.
func refusalOf(t *testing.T, body []byte) (code, msg string) {
	t.Helper()
	var out map[string]string
	require.NoErrorf(t, json.Unmarshal(body, &out), "%s", body)
	require.Lenf(t, out, 2, "a refusal is {error, code}: %s", body)
	require.NotEmpty(t, out["error"])
	return out["code"], out["error"]
}

func (f *chatFix) putDevice(id ident, node string, body map[string]string, cookie string) (int, []byte) {
	f.t.Helper()
	code, out, _ := f.call(id, "PUT", "/api/chat/devices/"+node, body, cookie)
	return code, out
}

// A well-formed code that was never issued.
func strangerCode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
}

func TestEnrolmentRefusalsCarryACode(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	laptop := ident{root, "nLaptop", "laptop"}

	// No session and no code: needs_session.
	code, body := f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "p"}, "")
	require.Equal(t, http.StatusForbidden, code)
	c, _ := refusalOf(t, body)
	require.Equal(t, "needs_session", c)

	// Wrong, malformed, used and expired codes: all bad_code, one message.
	issued := f.enrolmentCode(root)
	var words string
	for _, bad := range []string{strangerCode(), "not-a-code", issued + "x", " " + strangerCode()[:42] + "+ "} {
		code, body = f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "p", "proof": bad}, "")
		require.Equalf(t, http.StatusForbidden, code, "%q", bad)
		c, msg := refusalOf(t, body)
		require.Equal(t, "bad_code", c)
		if words == "" {
			words = msg
		}
		require.Equal(t, words, msg, "the reasons are not told apart")
	}
	// None of those touched the outstanding code; surrounding whitespace is
	// trimmed.
	code, body = f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "p", "proof": "  " + issued + "\n"}, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	code, body = f.putDevice(laptop, laptop.node, map[string]string{"label": "l", "proof": issued}, "")
	require.Equal(t, http.StatusForbidden, code, "used")
	c, msg := refusalOf(t, body)
	require.Equal(t, "bad_code", c, "used")
	require.Equal(t, words, msg)
	expiring := f.enrolmentCode(root)
	f.clock.advance(setup.ProofTTL)
	code, body = f.putDevice(laptop, laptop.node, map[string]string{"label": "l", "proof": expiring}, "")
	require.Equal(t, http.StatusForbidden, code, "expired")
	c, msg = refusalOf(t, body)
	require.Equal(t, "bad_code", c, "expired")
	require.Equal(t, words, msg)

	// A code enrols only the caller's own node.
	other := f.enrolmentCode(root)
	code, body = f.putDevice(laptop, "nSomeoneElse", map[string]string{"label": "x", "proof": other}, "")
	require.Equal(t, http.StatusForbidden, code)
	c, _ = refusalOf(t, body)
	require.Equal(t, "not_self", c)

	// A machine Papaya runs work on: worker, with a code or without.
	for _, proof := range []string{other, ""} {
		code, body = f.putDevice(rootBox, rootBox.node, map[string]string{"label": "b", "proof": proof}, "")
		require.Equal(t, http.StatusForbidden, code)
		c, _ = refusalOf(t, body)
		require.Equal(t, "worker", c)
	}

	// Approvals paused install-wide.
	// (A configured machine that no one can identify.)
	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = append(s.Machines, setup.Machine{Name: "offline", FQDN: "offline.tail0000.ts.net", User: "dev"})
	}))
	code, body = f.putDevice(laptop, laptop.node, map[string]string{"label": "l", "proof": other}, "")
	require.Equal(t, http.StatusConflict, code)
	c, _ = refusalOf(t, body)
	require.Equal(t, "paused", c)

	// A member: forbidden, on every enrolment route.
	for _, r := range []struct{ method, path string }{{"GET", "/api/chat/devices"}, {"PUT", "/api/chat/devices/" + alicePhone.node}, {"DELETE", "/api/chat/devices/" + rootPhone.node}} {
		code, body, _ := f.call(alicePhone, r.method, r.path, map[string]string{"label": "a"}, "")
		require.Equalf(t, http.StatusForbidden, code, "%s %s", r.method, r.path)
		c, _ := refusalOf(t, body)
		require.Equal(t, "forbidden", c)
	}
}

// hello says enrol on an admin's device that could be enrolled; enrolment
// and removal reach that device's open sockets at once, without a tick; the
// PUT mints no session.
func TestEnrolmentAndRemovalReachTheDevicesSocketsAtOnce(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	laptop := ident{root, "nLaptop", "laptop"}
	f.identifiedFirst()
	w := f.dial(laptop, dialOpts{})
	require.Equal(t, agent.ApprovalEnrol, w.hello.Capabilities.Approval)
	require.Equal(t, agent.ApprovalOtherDevice, f.approval(alicePhone, ""), "a member cannot enrol")
	require.Equal(t, agent.ApprovalOtherDevice, f.approval(rootBox, ""), "a worker can never be enrolled")

	phone := f.bootstrap()
	f.enrol(rootPhone, phone, laptop.node)
	require.Equal(t, agent.ApprovalConfirm, w.nextHello().Capabilities.Approval, "enrolled, and no session was minted")
	code, _, _ := f.call(rootPhone, "DELETE", "/api/chat/devices/"+laptop.node, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.Equal(t, agent.ApprovalEnrol, w.nextHello().Capabilities.Approval)

	// Self-enrolment with a code moves its own socket the same way.
	code, body := f.putDevice(laptop, laptop.node, map[string]string{"label": "l", "proof": f.enrolmentCode(root)}, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, agent.ApprovalConfirm, w.nextHello().Capabilities.Approval)
}

// A second PUT on an enrolled device relabels it, and needs an approving
// session on some enrolled device; a code never relabels.
func TestRelabellingNeedsAnApprovingSession(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, body := f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "kitchen"}, "")
	require.Equal(t, http.StatusForbidden, code)
	c, _ := refusalOf(t, body)
	require.Equal(t, "needs_session", c)
	code, body = f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "kitchen", "proof": f.enrolmentCode(root)}, "")
	require.Equal(t, http.StatusForbidden, code)
	c, _ = refusalOf(t, body)
	require.Equal(t, "needs_session", c, "a code never relabels")

	code, body = f.putDevice(rootPhone, rootPhone.node, map[string]string{"label": "kitchen"}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	d, ok := f.settings.Device(rootPhone.node)
	require.True(t, ok)
	require.Equal(t, "kitchen", d.Label)
}

// An admin gets the device list: label, who enrolled each and when, and
// which one is the calling device.
func TestTheDeviceListForAnAdmin(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.bootstrap()
	code, body, _ := f.call(rootPhone, "GET", "/api/chat/devices", nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var v struct {
		Devices []struct {
			NodeID     string `json:"nodeId"`
			Label      string `json:"label"`
			EnrolledBy string `json:"enrolledBy"`
			EnrolledAt int64  `json:"enrolledAt"`
		} `json:"devices"`
		Self struct {
			NodeID   string `json:"nodeId"`
			Enrolled bool   `json:"enrolled"`
			Worker   bool   `json:"worker"`
		} `json:"self"`
	}
	require.NoError(t, json.Unmarshal(body, &v))
	require.Len(t, v.Devices, 1)
	require.Equal(t, rootPhone.node, v.Devices[0].NodeID)
	require.Equal(t, rootPhone.name, v.Devices[0].Label)
	require.Equal(t, root, v.Devices[0].EnrolledBy)
	require.Equal(t, f.clock.Now().UnixMilli(), v.Devices[0].EnrolledAt)
	require.Equal(t, rootPhone.node, v.Self.NodeID)
	require.True(t, v.Self.Enrolled)
	require.False(t, v.Self.Worker)
}
