package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/internal/update"
	"github.com/martoast/papaya/test/harness"
)

type fixedUpdate update.Status

func (f fixedUpdate) Status() update.Status { return update.Status(f) }

// The admin is told about a newer release, with the installer command; with
// no checker (PAPAYA_UPDATE_CHECK=off) nothing is available.
func TestUpdateStatus(t *testing.T) {
	get := func(opts httpapi.Options) update.Status {
		h := hub.New(sshx.NewPool(harness.NewCountingDialer(nil), sshx.Config{}), hub.Options{UploadDir: filepath.Join(t.TempDir(), "up")})
		t.Cleanup(func() { h.CloseAll("test over") })
		api := httpapi.NewWithTranscriber(h,
			tsnode.NewAuth(whoIs{"alice@example.com"}, map[string]bool{"alice@example.com": true}, nil),
			nil, nil, nil, opts)
		srv := httptest.NewServer(api.Handler())
		t.Cleanup(srv.Close)
		res, err := http.Get(srv.URL + "/api/update")
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode)
		var s update.Status
		require.NoError(t, json.NewDecoder(res.Body).Decode(&s))
		return s
	}
	s := get(httpapi.Options{Update: fixedUpdate{Current: "0.4.1", Latest: "0.4.2", Available: true, Command: update.Command}})
	require.True(t, s.Available)
	require.Equal(t, "0.4.2", s.Latest)
	require.Equal(t, update.Command, s.Command)

	s = get(httpapi.Options{})
	require.False(t, s.Available)
	require.NotEmpty(t, s.Current)
}
