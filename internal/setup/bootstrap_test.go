package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAnEnrolmentCodeWorksOnceForItsLoginBeforeItExpires(t *testing.T) {
	dir := t.TempDir()
	path := ProofPathFor(filepath.Join(dir, "settings.json"))
	now := time.UnixMilli(1_800_000_000_000)

	code, err := IssueProof(path, "root@example.com", time.Minute, now)
	require.NoError(t, err)
	require.Len(t, code, 43, "32 random bytes")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(raw), code, "only the hash is stored")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	require.ErrorIs(t, ConsumeProof(path, "not-a-code", "root@example.com", now), ErrBadProof)
	other, err := IssueProof(filepath.Join(dir, "other.json"), "root@example.com", time.Minute, now)
	require.NoError(t, err)
	require.ErrorIs(t, ConsumeProof(path, other, "root@example.com", now), ErrBadProof, "another code")
	require.ErrorIs(t, ConsumeProof(path, code, "ops@example.com", now), ErrBadProof, "another login")
	require.NoError(t, ConsumeProof(path, code, "root@example.com", now), "a wrong guess did not burn it")
	require.ErrorIs(t, ConsumeProof(path, code, "root@example.com", now), ErrNoProof, "replay")

	code, err = IssueProof(path, "root@example.com", time.Minute, now)
	require.NoError(t, err)
	require.ErrorIs(t, ConsumeProof(path, code, "root@example.com", now.Add(time.Minute)), ErrBadProof, "expired")
	require.ErrorIs(t, ConsumeProof(path, code, "root@example.com", now), ErrNoProof, "an expired code is gone")

	// A new code replaces the outstanding one.
	first, err := IssueProof(path, "root@example.com", time.Minute, now)
	require.NoError(t, err)
	second, err := IssueProof(path, "root@example.com", time.Minute, now)
	require.NoError(t, err)
	require.ErrorIs(t, ConsumeProof(path, first, "root@example.com", now), ErrBadProof)
	require.NoError(t, ConsumeProof(path, second, "root@example.com", now))
}

func TestRemovingTheLastDeviceKeepsTheBootstrapConsumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	st, err := Open(path)
	require.NoError(t, err)
	require.False(t, st.BootstrapConsumed())
	require.NoError(t, st.SetBootstrapOwner("root@example.com"))
	require.NoError(t, st.EnrollDevice(Device{NodeID: "nPhone", Label: "phone", EnrolledBy: "root@example.com"}, false))
	require.True(t, st.BootstrapConsumed())
	removed, err := st.RemoveDevice("nPhone")
	require.NoError(t, err)
	require.True(t, removed)
	require.Empty(t, st.Devices())
	require.True(t, st.BootstrapConsumed(), "removing the last device does not reopen the bootstrap")

	again, err := Open(path)
	require.NoError(t, err)
	require.True(t, again.BootstrapConsumed(), "kept across a restart")
	require.Equal(t, "root@example.com", again.BootstrapOwner())
	owner, err := ReadBootstrapOwner(path)
	require.NoError(t, err)
	require.Equal(t, "root@example.com", owner)
}

func TestAVersionTwoFileWithDevicesHasUsedItsBootstrap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version":2,"devices":[{"nodeId":"nPhone","label":"p","role":"person"}]}`), 0o600))
	st, err := Open(path)
	require.NoError(t, err)
	require.True(t, st.BootstrapConsumed())
}

func TestMachineIDsSayExactlyOneThing(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	require.NoError(t, err)
	require.Error(t, st.SetMachineID(MachineID{Host: "box"}), "neither")
	require.Error(t, st.SetMachineID(MachineID{Host: "box", NodeID: "nBox", NotTailnet: true}), "both")
	require.Error(t, st.SetMachineID(MachineID{Host: "box", NodeID: "bad id"}))
	require.Error(t, st.SetMachineID(MachineID{Host: "lan", NotTailnet: true, Address: "192.168.1.2:22"}), "a plain host needs its host key")
	require.NoError(t, st.SetMachineID(MachineID{Host: "box", NodeID: "nBox", VerifiedAt: 1, FirstAt: 1}))
	require.NoError(t, st.SetMachineID(MachineID{Host: "box", NodeID: "nBox", VerifiedAt: 2, FirstAt: 2}))
	require.NoError(t, st.SetMachineID(MachineID{Host: "lan", NotTailnet: true, Address: "192.168.1.2:22", HostKey: "SHA256:k", VerifiedAt: 3, FirstAt: 3}))
	ids := st.MachineIDs()
	require.Len(t, ids, 2)
	require.Equal(t, MachineID{Host: "box", NodeID: "nBox", VerifiedAt: 2, FirstAt: 1}, ids[0], "re-verified: first seen kept")
}

// An enrolment code is exactly 43 characters of strict unpadded base64url;
// surrounding whitespace is trimmed, anything else is refused before any
// lookup.
func TestAnEnrolmentCodeHasOneExactForm(t *testing.T) {
	code, err := IssueProof(filepath.Join(t.TempDir(), "proof.json"), "root@example.com", ProofTTL, time.UnixMilli(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != ProofLen || !ValidProofFormat(code) || !ValidProofFormat(" \t"+code+"\n") {
		t.Fatalf("a code as issued must be valid: %q", code)
	}
	for _, bad := range []string{"", code[:42], code + "A", code + "=", code[:42] + "+", code[:42] + "/", "a b" + code[3:]} {
		if ValidProofFormat(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	// A stray low bit in the last character changes nothing in the bytes but
	// is not the canonical form.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	alt := alphabet[strings.IndexByte(alphabet, code[42])+1] // the canonical one has its low bits zero
	if ValidProofFormat(code[:42] + string(alt)) {
		t.Errorf("accepted a non-canonical final character")
	}
}
