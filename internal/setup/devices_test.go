package setup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func deviceStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	require.NoError(t, err)
	return st
}

func TestDevicesSurviveARestartAndBumpTheVersion(t *testing.T) {
	st := deviceStore(t)
	require.NoError(t, st.EnrollDevice(Device{NodeID: "nPhone1", Label: " phone ", EnrolledBy: "admin@example.com", EnrolledAt: 7}, true))

	again, err := Open(st.path)
	require.NoError(t, err)
	require.Equal(t, []Device{{NodeID: "nPhone1", Label: "phone", Role: DevicePerson, EnrolledBy: "admin@example.com", EnrolledAt: 7}}, again.Devices())

	raw, err := os.ReadFile(st.path)
	require.NoError(t, err)
	var onDisk struct {
		Version int `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &onDisk))
	require.Equal(t, 3, onDisk.Version)
}

func TestAVersionOneFileReadsWithNoDevices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"complete":true,"machines":[{"name":"box"}]}`), 0o600))
	st, err := Open(path)
	require.NoError(t, err)
	require.Empty(t, st.Devices())
	require.Equal(t, []string{"box"}, st.Hosts())
}

func TestOnlyOneFirstDeviceCanBeEnrolled(t *testing.T) {
	st := deviceStore(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = st.EnrollDevice(Device{NodeID: "n" + string(rune('A'+i)), Label: "d"}, true)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else {
			require.ErrorIs(t, err, ErrNotFirstDevice)
		}
	}
	require.Equal(t, 1, ok, "exactly one bootstrap enrolment may win")
	require.Len(t, st.Devices(), 1)

	// Without firstOnly a second device is added.
	require.NoError(t, st.EnrollDevice(Device{NodeID: "nOther", Label: "laptop"}, false))
	require.Len(t, st.Devices(), 2)
}

func TestEnrolRefusesWhatCannotBeStored(t *testing.T) {
	st := deviceStore(t)
	for name, d := range map[string]Device{
		"empty id":       {NodeID: "", Label: "x"},
		"path id":        {NodeID: "../etc", Label: "x"},
		"newline id":     {NodeID: "n1\nforged", Label: "x"},
		"long id":        {NodeID: string(make([]byte, 65)), Label: "x"},
		"empty label":    {NodeID: "n1", Label: "  "},
		"control label":  {NodeID: "n1", Label: "a\x1bb"},
		"too long label": {NodeID: "n1", Label: string(make([]rune, 65))},
	} {
		err := st.EnrollDevice(d, false)
		require.Truef(t, errors.Is(err, ErrInvalidDevice), "%s: %v", name, err)
	}
	require.Empty(t, st.Devices())
}

func TestRelabelAndRemove(t *testing.T) {
	st := deviceStore(t)
	require.NoError(t, st.EnrollDevice(Device{NodeID: "n1", Label: "old", EnrolledBy: "a", EnrolledAt: 1}, false))
	require.NoError(t, st.EnrollDevice(Device{NodeID: "n1", Label: "new", EnrolledBy: "b", EnrolledAt: 2}, false))
	d, ok := st.Device("n1")
	require.True(t, ok)
	require.Equal(t, Device{NodeID: "n1", Label: "new", Role: DevicePerson, EnrolledBy: "a", EnrolledAt: 1}, d, "relabelling keeps who enrolled it")

	_, ok = st.Device("N1")
	require.False(t, ok, "node ids are compared exactly")
	_, ok = st.Device("")
	require.False(t, ok)

	removed, err := st.RemoveDevice("n1")
	require.NoError(t, err)
	require.True(t, removed)
	removed, err = st.RemoveDevice("n1")
	require.NoError(t, err)
	require.False(t, removed)
	require.Empty(t, st.Devices())
}
