package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/config"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/tsnode"
)

type adminWho struct{}

func (adminWho) WhoIs(context.Context, string) (*apitype.WhoIsResponse, error) {
	return &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nPhone", Name: "phone.tail0000.ts.net."},
		UserProfile: &tailcfg.UserProfile{LoginName: "admin@example.com"},
	}, nil
}

func chatServer(t *testing.T, cfg *config.Config) (*httptest.Server, func()) {
	t.Helper()
	api := httpapi.New(nil, tsnode.NewAuth(adminWho{}, map[string]bool{"admin@example.com": true}, nil), nil,
		fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}, httpapi.Options{Hostname: "papaya"})
	closeChat, err := enableChat(cfg, api)
	require.NoError(t, err)
	srv := httptest.NewServer(api.Handler())
	return srv, func() { srv.Close(); closeChat() }
}

func TestWithoutTheSwitchChatDoesNotExist(t *testing.T) {
	state := t.TempDir()
	srv, done := chatServer(t, &config.Config{StateDir: state})
	defer done()

	for _, r := range []struct{ method, path string }{
		{"GET", "/api/threads"},
		{"POST", "/api/threads"},
		{"GET", "/api/threads/t1/history"},
		{"GET", "/api/items/i1"},
		{"GET", "/api/chat/devices"},
		{"PUT", "/api/chat/devices/nPhone"},
		{"POST", "/api/chat/session"},
		{"GET", "/ws/chat"},
	} {
		req, err := http.NewRequest(r.method, srv.URL+r.path, nil)
		require.NoError(t, err)
		req.Header.Set("Origin", srv.URL)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equalf(t, http.StatusNotFound, resp.StatusCode, "%s %s", r.method, r.path)
	}
	entries, err := os.ReadDir(state)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing of chat may be created on disk")
}

func TestWithTheSwitchTheStoreLivesInTheStateDir(t *testing.T) {
	state := t.TempDir()
	srv, done := chatServer(t, &config.Config{StateDir: state, Chat: true})
	defer done()

	resp, err := srv.Client().Get(srv.URL + "/api/threads")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	info, err := os.Stat(filepath.Join(state, "chat"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "the chat directory is private")
	_, err = os.Stat(filepath.Join(state, "chat", "papaya.db"))
	require.NoError(t, err)
}
